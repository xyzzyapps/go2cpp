# go2cpp v2 - typed frontend rewrite

The legacy line-based transpiler (v0.4.0) is preserved in git history
(commit 580c7dc). This file tracks the v2 rewrite.

## Approved decisions

- Frontend: `go/parser` + `go/ast`, type checking with `go/types`.
- Standard library: real export data via `importer.Default()`, with a
  source-importer fallback.
- Backend: single-translation-unit C++20; `extern "C"` at FFI boundaries.
- Garbage collector: Boehm-Demers-Weiser conservative GC (libgc).
- Goroutines, channels and select are dropped entirely (clear diagnostics).
- Input language: Go before generics (Go 1.17 syntax level).
- Minimum library surface: `fmt` (Print/Println/Printf/Sprintf/Sprint),
  `strings` basics, `strconv`, `os.Exit`, `time.Sleep`, `errors.New`.
- FFI: both directions - `//go:extern` to call C, `//go:export` to expose Go.
- Rewrite in place; reuse `testcases/` as the acceptance suite.

## Phases

- [x] Plan recorded, toolchain probed (g++ 16.1, libgc, clang-format present)
- [x] Loader: parse single-file main package + local imported packages,
      type check with go/types, custom importer (local dirs + stdlib)
- [x] Syntax gate: reject generics, goroutines, channels, select, cgo
- [x] Emitter core: C++ type mapping, name mangling, program assembly
- [x] Declarations: structs (topological order), named types, consts, vars,
      functions, methods, multiple returns, named results, variadic
- [x] Statements: if/for/range/switch/fallthrough/goto/labels/break/continue,
      defer (function scoped), incdec, blocks, local declarations
- [x] Expressions: literals, calls, conversions, builtins, composite
      literals, slices, maps, indexing, selectors (fields/methods), closures,
      multi-value expansion, zero values, nil, constant folding
- [x] Runtime: Boehm GC helpers, go_slice, maps, string/rune helpers,
      go_format, fmt shims, defer chain, panic
- [x] Interfaces: fat pointer (data + itab), per-interface itab structs,
      method thunks, concrete conversions, concrete assertions, nil,
      printing, error interface (type switches still unsupported)
- [x] FFI: //go:extern declarations, //go:export wrappers, type mapping,
      //go:link flags (testcases: ffi_extern, raylib_ffi)
- [x] Packages: local package loading and cross-package name mangling
- [x] Test suite: 58 testcases pass (go test), incl. ffi and gc testcases
- [x] Docs: SPEC.md, README.md, DIFFERENCES.md rewritten for v2
- [x] Legacy cleanup: old line-based implementation removed

## Open items for later sessions

- Map reference semantics: currently value-based (`std::unordered_map`);
  consider a GC-backed `go_map` wrapper.
- `recover()` has no full panic/unwind implementation yet.
- Type switches and interface-to-interface conversions.
- Struct/array equality operator generation.
- Multi-value call expansion beyond single-argument positions.
- Package-level initializer dependency order.
- `fmt.Fprintf`, `strings.NewReader`, more of the standard library.
- Unit tests for emitter helpers (currently end-to-end only).
