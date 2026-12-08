package main

// go2cpp v2: a Go-syntax-compatible compiler that emits C++20.
//
// Pipeline:
//
//	Go source -> go/parser -> go/types (with local + stdlib importer)
//	          -> emitter (expr.go, stmt.go, decl.go, emit.go)
//	          -> C++20 translation unit -> clang-format -> $CXX -> executable
//
// The runtime (runtime.go) provides Boehm GC allocation, Go slices, maps,
// strings/rune helpers, fmt shims, defer chains, panic and interfaces.

import (
	"bytes"
	"fmt"
	"go/token"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const versionString = "go2cpp 0.1.0 (typed frontend)"

// usage prints the command line help.
func usage() {
	fmt.Println(`usage: go2cpp [options] [file.go]

options:
  -o [output]  format the generated C++ with clang-format (default) and,
               when an output file is given, compile it to that file
  -O           do not format the generated C++

Without a file argument the Go source is read from stdin. Without an output
file the generated C++ is printed to stdout.

FFI directives (in Go comments):
  //go:extern   on a bodyless func declaration: the function is provided by C
  //go:export   on a func with a body: emit an extern "C" wrapper for C`)
}

func main() {
	format := true
	outputFilename := ""
	inputFilename := ""
	args := os.Args[1:]
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; arg {
		case "--version":
			fmt.Println(versionString)
			return
		case "--help", "-h", "-help":
			usage()
			return
		case "-o":
			format = true
		case "-O":
			format = false
		default:
			if inputFilename == "" {
				inputFilename = arg
			} else if outputFilename == "" {
				outputFilename = arg
			} else {
				log.Fatalf("go2cpp: unexpected argument %q", arg)
			}
		}
	}

	var source []byte
	var err error
	if inputFilename != "" {
		source, err = os.ReadFile(inputFilename)
	} else {
		source, err = io.ReadAll(os.Stdin)
	}
	if err != nil {
		log.Fatal(err)
	}

	cpp, linkFlags, err := compileToCpp(inputFilename, source)
	if err != nil {
		log.Fatal(err)
	}
	if format {
		cpp = formatCpp(cpp)
	}
	if outputFilename == "" {
		fmt.Print(cpp)
		return
	}
	if err := buildExecutable(cpp, outputFilename, linkFlags); err != nil {
		fmt.Print(cpp)
		log.Fatal(err)
	}
}

// baseDir returns the directory used to resolve imports of the input file.
func baseDir(filename string) string {
	if filename == "" {
		return "."
	}
	return filepath.Dir(filename)
}

// compileToCpp runs the full front end and emitter on Go source, returning
// the generated C++ and extra linker flags from //go:link directives.
func compileToCpp(filename string, source []byte) (string, []string, error) {
	fset := token.NewFileSet()
	l := newLoader(fset, baseDir(filename))
	mainUnit, err := l.loadMainFile(filename, source)
	if err != nil {
		return "", nil, err
	}
	externs, exports, err := scanFFIDirectives(l.units)
	if err != nil {
		return "", nil, err
	}
	cpp, err := emitProgram(fset, l.units, mainUnit, externs, exports)
	if err != nil {
		return "", nil, err
	}
	return cpp, scanLinkFlags(l.units), nil
}

// formatCpp formats generated C++ with clang-format, falling back to the
// unformatted source when clang-format is not available.
func formatCpp(cpp string) string {
	cmd := exec.Command("clang-format", "-style={BasedOnStyle: Webkit, ColumnLimit: 99}")
	cmd.Stdin = strings.NewReader(cpp)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "clang-format is not available, the output will look ugly!")
		return cpp
	}
	return out.String()
}

// buildExecutable compiles the generated C++ and writes the linked binary to
// outputFilename. The C++ compiler is $CXX (default g++). linkFlags are
// extra flags from //go:link directives (libraries, linker options).
func buildExecutable(cpp, outputFilename string, linkFlags []string) error {
	// A .exe suffix keeps MinGW drivers from appending their own suffix.
	tmp, err := os.CreateTemp("", "go2cpp*.exe")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	tmp.Close()
	defer os.Remove(tmpName)

	cxx := "g++"
	if v := os.Getenv("CXX"); v != "" {
		cxx = v
	}
	args := []string{"-x", "c++", "-std=c++20", "-O2", "-pipe", "-Wfatal-errors", "-o", tmpName, "-"}
	args = append(args, linkFlags...)
	args = append(args, "-lgc")
	cmd := exec.Command(cxx, args...)
	cmd.Stdin = strings.NewReader(cpp)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("C++ compilation failed: %v\n%s", err, stderr.String())
	}
	data, err := os.ReadFile(tmpName)
	if err != nil {
		return err
	}
	return os.WriteFile(outputFilename, data, 0755)
}
