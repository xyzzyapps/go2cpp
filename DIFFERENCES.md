# DIFFERENCES.md - Go vs. go2cpp-generated C++

This document describes how programs compiled with go2cpp differ from the
same programs running under real Go. The v2 compiler parses and type checks
full Go syntax with `go/parser`/`go/types`, so differences are semantic, not
syntactic.

Verified with MSYS2 UCRT64 g++ 16.1 (`-std=c++20`) against Go 1.26.1 using
the testcase suite in `testcases/`.

---

## 1. Supported input language

Go syntax up to (but excluding) generics, i.e. the Go 1.17 language level,
minus these constructs, which are rejected with a clear error:

| Construct | Status |
|---|---|
| `go` statements (goroutines) | Not supported |
| `chan` types, `make(chan)`, sends, receives | Not supported |
| `select` | Not supported |
| Generics (type parameters, instantiation) | Not supported |
| cgo (`import "C"`) | Not supported (use `//go:extern`) |

Everything else in the Go 1.17 grammar is parsed and type checked; the
emitter supports the constructs exercised by the test suite and reports an
error for what it cannot lower.

## 2. Type mapping

| Go type | C++ type |
|---|---|
| `string` | `std::string` |
| `int` / `uint` | `std::int64_t` / `std::uint64_t` |
| `intN` / `uintN` | `std::intN_t` / `std::uintN_t` |
| `byte` / `rune` | `std::uint8_t` / `std::int32_t` |
| `float32` / `float64` | `float` / `double` |
| `[]T` | `go_slice<T>` |
| `[N]T` | `std::array<T, N>` |
| `map[K]V` | `std::unordered_map<K, V>` |
| `*T` | `T*` |
| `func(A) R` | `std::function<R(A)>` |
| multiple returns | `std::tuple<...>` |
| interface | `{ void* data; const itab_I* tab; }` |
| struct | C++ `struct` with a generated `_str()` |

## 3. Memory and garbage collection

The generated code uses the Boehm-Demers-Weiser conservative collector
(libgc). `GC_MALLOC`-allocated objects are reclaimed automatically; C++
destructors of collected objects are **not** run, so resources held by
collected objects (open files, etc.) are not released deterministically.
Stack objects still use RAII.

Address-taken local variables are promoted to GC heap allocations, so the
common Go escape pattern (`return &x`) works. Escapes the compiler does not
see (for example storing a pointer into a package-level variable through a
function call) can still dangle. Slices created from a local array's stack
storage share that stack storage (see 3.3).

## 3.1 Map value semantics

Go maps are reference types: assigning a map copies the reference.
`std::unordered_map` is used directly, so assignment **copies the map**:

```go
m := map[string]int{"a": 1}
n := m
n["b"] = 2
// Go: m also has "b". go2cpp: m is unchanged.
```

Map iteration order is unspecified in both languages (Go randomizes it,
C++ does not).

## 3.2 Struct equality

No `operator==` is generated for structs, so comparing struct values with
`==` does not compile yet. Basic types, strings and pointers compare fine.

## 3.3 Slices

`[]T` is a `go_slice<T>` { data, len, cap } with Go semantics: slicing
shares the backing array, `append` grows, `len`/`cap`/`copy` behave like Go.
Bounds violations throw a Go-style panic message.

Slicing a Go array yields a view into the array; for a local array this
points at stack storage (see 3).

## 3.4 Closures

Func literals become C++ lambdas capturing by reference (`[&]`). Closures
that escape the scope of the captured variables dangle; Go moves the
captured variables to the heap. Defers are safe because they run before the
function returns.

## 3.5 defer

`defer` is function-scoped: statements push closures onto a
`go_defer_chain` that runs LIFO at function exit (normal return and panic).
Arguments and the receiver are evaluated at defer time, as in Go.

`recover()` is only partially implemented: it marks a panic as recovered
inside the catch wrapper but does not return the panic value.

## 4. Interfaces

Interfaces are fat pointers: a data pointer plus a pointer to a generated
interface table with method thunks. Conversions from concrete types,
dynamic method calls, nil checks and printing work.

- Type assertions to concrete types work (`x.(T)`, `v, ok := x.(T)`).
- No type switches.
- No interface-to-interface conversion (assigning a non-empty interface to
  `interface{}` or another interface does not compile).
- Assertion identity is the C++ type: distinct Go named types with the same
  underlying C++ representation (for example two named integer types) are
  indistinguishable at runtime.
- A nil interface is `tab == nullptr`; a typed nil pointer inside an
  interface is not nil, matching Go.

## 5. Numeric and string behavior

- Integer overflow: Go wraps for signed integers; signed C++ overflow is
  undefined behavior in theory (g++ wraps in practice).
- Integer division by zero: Go panics; C++ is undefined behavior.
- Shifts with negative counts: Go panics; C++ is undefined behavior.
- Float formatting uses `std::to_chars` (shortest round-trip), which can
  differ from Go's `%v` in exponent thresholds.
- String iteration (`range`) decodes UTF-8 runes; invalid sequences yield
  U+FFFD like Go.

## 6. fmt and printing

`fmt.Println`, `Print`, `Printf`, `Sprintf`, `Sprint` and `Errorf` are
implemented by C++ shims. Supported verbs: `%v %s %d %f %t %x %X %g %q %%`.

Differences from Go:
- Width/precision/flags are parsed but ignored.
- Extra arguments are dropped; missing arguments leave the verb literal.
- `%q` does not escape the value.
- `%x` on strings does not hex-encode them.
- Structs print with a generated `_str()` (`{field field}`), pointers to
  them with an `&` prefix.
- Map printing order is the C++ order.
- Functions print as `<func>` and unsupported values as `<unsupported>`.

## 7. Standard library

Only the functions listed in the README exist. Anything else is a compile
error ("unsupported standard library function").

`strconv` error results are the real `error` interface; `err != nil` and
`err.Error()` work.

`time.Sleep` takes the Go `time.Duration` in nanoseconds, so
`100 * time.Millisecond` sleeps exactly like Go.

## 8. Packages and initialization

Local packages are type checked and emitted into the same translation unit;
all package-level names are prefixed with the package name. Cross-package
calls, types, constants and variables work. Import cycles are detected.

Package-level variable initializers and `init()` functions run per package in
dependency order, but initializers within a package run in declaration
order, not Go's dependency order. A variable used by an earlier initializer
must be declared earlier.

## 9. FFI (`//go:extern`, `//go:export`)

- Extern type mapping: `int`/`uint` -> C `int`/`unsigned int`,
  `int64`/`uint64` -> `std::int64_t`/`std::uint64_t`, `string` ->
  `const char*` (temporary NUL-terminated copy), `*byte` -> `char*`.
- Strings passed to C are temporaries valid only during the call; the C
  function must not retain the pointer.
- Exported wrappers accept at most one return value and only C-compatible
  types (numbers, bool, pointers).
- `//go:link <flags>` passes raw flags to the C++ compiler command line
  (for example `-lraylib`); go2cpp itself does not validate them.

## 10. Not supported (requires runtime/runtime design)

- Goroutines, channels, `select`.
- Generics.
- Full standard library, `reflect`, `unsafe` beyond `unsafe.Pointer` mapping.
- Type switches, interface-to-interface conversion.
- Full `recover` semantics.
- Stack growth, goroutine scheduler.
