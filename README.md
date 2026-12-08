# go2cpp

Compiles Go to native executables via C++20.

go2cpp translates a Go program into a single C++20 translation unit and
links it with a C++ compiler. It is not meant to convert entire existing Go
programs, but to help port parts of them to C++, or to write programs from
scratch in Go and continuously check that they still compile as C++.

The compiler is built on Go's own `go/parser` and `go/types`, so it
understands real Go syntax and resolves names semantically. The input
language level is Go before generics (Go 1.17 syntax).

## Features and limitations

- Full Go parsing and type checking; clear diagnostics for unsupported
  constructs (generics, goroutines, channels, select, cgo).
- Boehm garbage collector for the generated code (Go-like memory
  management without manual `delete`).
- `[]T` slices keep Go semantics: shared backing array, `len`, `cap`,
  `append`, slicing expressions.
- Interfaces via fat pointers (data + interface table with Go-style
  dynamic dispatch).
- FFI in both directions with `//go:extern` and `//go:export` directives.
- Only a small part of the standard library is implemented (see below).
- No goroutines, channels or `select`: they are rejected at compile time.

## Required dependencies

Building the compiler:
- the Go toolchain (no third-party Go modules).

Running the generated code:
- `g++` (or `clang++`) with C++20 support, plus the Boehm GC library
  (`libgc`). On MSYS2: `mingw-w64-ucrt-x86_64-gc`.
- `clang-format` is optional; without it the generated C++ is printed
  unformatted.

The C++ compiler is `g++` by default and can be overridden with `CXX`, for
example `CXX=clang++` or, on Windows, the full path
`C:\msys64\ucrt64\bin\g++.exe`.

## Build

    go build

## Usage

Print the generated C++ for a Go file:

    go2cpp main.go

Compile and link an executable:

    go2cpp main.go -o main

Skip clang-format:

    go2cpp main.go -O

Read Go from stdin:

    cat main.go | go2cpp

## Calling C and exposing Go

`//go:extern` on a bodyless function declaration calls a C function. Go
`string` becomes `const char*`, `int` becomes C `int`.

```go
//go:extern
func puts(s string) int
```

`//go:export` emits an `extern "C"` wrapper with C-compatible types:

```go
//go:export
func Add(a, b int) int { return a + b }
```

This is go2cpp's own FFI, deliberately different from cgo: no `import "C"`,
no preamble parsing, just directives on ordinary Go declarations.

Extra libraries are linked with `//go:link`:

```go
//go:link -lraylib

//go:extern
func ColorToInt(color Color) int
```

`testcases/raylib_ffi.go` calls into raylib (the C library) through
`extern "C"` declarations without opening a window.

## Supported standard library

- `fmt`: `Print`, `Println`, `Printf`, `Sprintf`, `Sprint`, `Errorf`
- `strings`: `Contains`, `HasPrefix`, `HasSuffix`, `Index`, `Join`,
  `Replace`, `ReplaceAll`, `Split`, `SplitN`, `TrimSpace`
- `strconv`: `Itoa`, `Atoi`, `ParseFloat`, `ParseInt`
- `os`: `Exit`, `Stdout`, `Stderr`, `Stdin`
- `time`: `Sleep` (and the `Duration` constants)
- `errors`: `New`
- `math`: `Sqrt`, `Abs`, `Pow`, `Floor`, `Ceil`
- builtins: `len`, `cap`, `append`, `copy`, `make`, `new`, `delete`,
  `panic`, `print`, `println`

## Testing

The end-to-end suite runs every testcase with `go run` and with
go2cpp + the C++ compiler, and compares the outputs:

    go test

On Windows, point `CXX` at the MinGW compiler first:

    $env:CXX = "C:\msys64\ucrt64\bin\g++.exe"; go test

## General info

- Version: 0.1.0
- License: MIT
