# go2cpp v2 — Software Requirements Specification

Version: 0.1.0 (typed frontend rewrite)
License: MIT

## 1. Overview

go2cpp is a source-to-source compiler that translates a Go program into a
single C++20 translation unit and links it into a native executable with an
external C++ compiler. The v2 frontend is built on the standard library's
`go/parser` and `go/types`, so it understands real Go syntax and resolves
every identifier by its semantic object instead of rewriting text.

The intended use is to port parts of Go programs to C++, or to write
programs in Go and continuously verify that they can be compiled as C++.

The input language level is Go before generics (Go 1.17 syntax).

## 2. Functional requirements

- FR1: Read a Go source file (argument) or stdin.
- FR2: Parse it with `go/parser` and type check it with `go/types`.
- FR3: Resolve imports in two categories:
  - local packages: directories containing `.go` files, resolved from the
    enclosing `go.mod` module root or relative to the importing file; they
    are parsed and type checked recursively (dependency order, cycle
    detection);
  - standard library packages: imported from the host Go installation
    (`importer.Default()`), with a source-importer fallback.
- FR4: Reject unsupported syntax with clear diagnostics: channels, `go`
  statements, `select`, `cgo` (`import "C"`), generic declarations and
  generic instantiations.
- FR5: Emit one C++20 translation unit:
  includes and runtime, type declarations, extern "C" declarations,
  function prototypes and definitions, globals, interface tables, package
  init functions, `int main()`.
- FR6: Format the generated C++ with `clang-format` (Webkit style, column
  limit 99) unless `-O` is given; fall back to unformatted output when
  clang-format is unavailable.
- FR7: Compile the generated C++ with `$CXX` (default `g++`):
  `-x c++ -std=c++20 -O2 -pipe -Wfatal-errors -o <temp> - -lgc`.
- FR8: Without an output filename, print the generated C++ to stdout.
  With `-o <file>`, write the linked executable to `<file>`.
- FR9: On C++ compilation failure, print the generated source and the
  compiler diagnostics, then exit non-zero.
- FR10: The generated program's output must match `go run` (map iteration
  order excepted), except for the documented differences in DIFFERENCES.md.
- FR11: FFI, both directions:
  - calling C: a bodyless function declaration annotated `//go:extern` is
    emitted as an `extern "C"` prototype with C-friendly types;
  - exposing Go: a function with a body annotated `//go:export` gets an
    `extern "C"` wrapper with C-compatible parameter and result types;
  - linking: `//go:link <flags>` appends flags (for example `-lraylib`) to
    the C++ compiler command line.
- FR12: Memory is managed by the Boehm-Demers-Weiser conservative garbage
  collector (libgc): composite literals behind `&`, `new(T)` and
  address-taken locals are allocated with `GC_MALLOC`.
- FR13: Local variables whose address is taken are promoted to GC heap
  allocations so they can escape the declaring function.

## 3. Non-functional requirements

- NFR1: The compiler itself builds with the standard Go toolchain only
  (no third-party Go dependencies).
- NFR2: Generated code is C++20 and compiles with g++ or clang++.
- NFR3: Unsupported constructs fail with a diagnostic, never with silently
  broken generated code where avoidable.

## 4. Architecture

```
 Go file / stdin
      |
      v
 loader.go: go/parser  ──>  ast.File
      |
      v
 loader.go: go/types Config.Check (per package)
      |- Import(path):
      |    local dir? ──> parse + check recursively (units appended deps first)
      |    else ──────> importer.Default() (stdlib export data)
      |- types.Info: Types, Defs, Uses, Selections, Implicits, Scopes, Instances
      |
      v
 ffi.go: scan //go:extern and //go:export directives
      |
      v
 emit.go: emitProgram (program layout, type mapping, names, anon structs)
      |- emitTypes   (forward decls, interface structs/itabs, aliases, structs)
      |- emitConsts  (constant values from go/types)
      |- emitExterns (extern "C" prototypes)
      |- emitGlobals (zero-initialized declarations)
      |- emitProtos  (function prototypes)
      |- emitFuncs   (captured first: bodies request itabs)
      |    stmt.go   (control flow, switch desugaring, defer, declarations)
      |    expr.go   (calls, builtins, conversions, literals, closures)
      |    decl.go   (functions, itab instances and thunks, exports)
      |- emitItabs   (interface table instances spliced before the bodies)
      |- emitInits   (package init: var initializers + user init())
      |- emitMain    (GC_INIT, package inits, user main)
      |
      v
 runtime.go: C++ runtime (Boehm GC, go_slice, go_format, fmt shims,
             defer chain, panic, interfaces, stdlib shims)
      |
      v
 clang-format (optional) -> $CXX (g++) -lgc -> executable
```

### 4.1 Files

| File | Responsibility |
|---|---|
| `main.go` | CLI, pipeline driver, clang-format and C++ compiler invocation |
| `loader.go` | Parsing, package resolution, `go/types` checking, syntax gate |
| `emit.go` | Emitter core: names, type mapping, program layout, type section |
| `decl.go` | Function/method emission, interface table instances, exports |
| `stmt.go` | Statement emission (if/for/range/switch/goto/defer/decls) |
| `expr.go` | Expression emission (calls, builtins, conversions, literals) |
| `ffi.go` | `//go:extern` / `//go:export` directive scanning |
| `runtime.go` | The embedded C++ runtime |
| `main_test.go` | End-to-end tests: `go run` vs compiled binary per testcase |
| `testcases/` | Go sample programs used by the tests |

### 4.2 Type mapping

| Go | C++ |
|---|---|
| `bool` | `bool` |
| `int` / `uint` | `std::int64_t` / `std::uint64_t` (64-bit like Go on amd64) |
| `intN` / `uintN` | `std::intN_t` / `std::uintN_t` |
| `byte` / `rune` | `std::uint8_t` / `std::int32_t` |
| `float32` / `float64` | `float` / `double` |
| `string` | `std::string` |
| `[]T` | `go_slice<T>` (shared backing array, len, cap) |
| `[N]T` | `std::array<T, N>` |
| `map[K]V` | `std::unordered_map<K, V>` |
| `*T` | `T*` (GC allocated pointee when created by `&`/`new`) |
| `func(...) ...` | `std::function<Ret(Args...)>` |
| struct | `struct` with fields and a Go-style `_str()` method |
| interface | `{ void* data; const itab_I* tab; }` fat pointer |
| multiple returns | `std::tuple<...>` |
| named types | `using` alias or struct definition |

### 4.3 Naming

- Package-level objects: `<package>_<Name>`, e.g. `utils_Max`.
- Methods: `<package>_<Type>_<Method>`, e.g. `main__Rect_Area`.
- Interface tables: `_itab_<concrete>_<interface>`, thunks
  `_thunk_<concrete>_<interface>_<n>`.
- Locals: original name, renamed with `_2`, `_3` suffixes on shadowing.

### 4.4 Global state

The emitter is single threaded. Per-function state (function context,
local names, temporaries, branch targets) is saved and restored around
nested function literals. Interface table requests are collected during
body emission and emitted before the bodies that reference them.

## 5. CLI

```
go2cpp [options] [file.go]

-o [output]   format with clang-format (default) and compile to output
-O            do not format
--version     print the version
--help        print usage
```

`CXX` overrides the C++ compiler (default `g++`). `clang-format` must be
on PATH for formatting.

## 6. FFI

```
 //go:extern
 func puts(s string) int        // C provides puts

 //go:export
 func Add(a, b int) int { ... } // extern "C" int Add(int, int)
```

Extern type mapping: `int`/`uint` become C `int`/`unsigned int`,
`int64`/`uint64` become `std::int64_t`/`std::uint64_t`, `string` becomes
`const char*` (a temporary NUL-terminated copy is passed), `*byte` becomes
`char*`, other types map like the normal type mapping.

## 7. Build and verification

```
go build
$env:CXX = "C:\msys64\ucrt64\bin\g++.exe"; go test
```

Dependencies for the generated code: a C++20 compiler and libgc
(MSYS2: `mingw-w64-ucrt-x86_64-gc`), plus clang-format for formatting.

## 8. Known limitations

See DIFFERENCES.md. Summary: no goroutines/channels/select, no generics,
no full standard library, map values have value semantics, closures that
escape their scope capture by reference, `recover` is incomplete, no
type switches, no interface-to-interface conversion, package-level
initializers run in declaration order.
