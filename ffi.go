package main

// FFI directive scanning.
//
// go2cpp uses its own FFI directives instead of cgo:
//
//	//go:extern
//	func puts(s string) int        // bodyless: C provides the function
//
//	//go:export
//	func Add(a, b int) int { ... } // emits an extern "C" wrapper "Add"
//
// Calling C: the bodyless function is declared as extern "C" with
// C-friendly types (Go string becomes const char*, *byte becomes char*).
// Exposing Go: the wrapper has extern "C" linkage and C-compatible types.

import (
	"fmt"
	"go/ast"
	"go/types"
	"strings"
)

// scanFFIDirectives collects //go:extern and //go:export function objects.
func scanFFIDirectives(units []*packageUnit) (externs, exports map[types.Object]bool, err error) {
	externs = map[types.Object]bool{}
	exports = map[types.Object]bool{}
	for _, u := range units {
		for _, f := range u.files {
			for _, decl := range f.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok {
					continue
				}
				obj, _ := u.info.Defs[fd.Name].(*types.Func)
				if obj == nil {
					continue
				}
				if hasDirective(fd, "go:extern") {
					if fd.Body != nil {
						return nil, nil, fmt.Errorf("go2cpp: %v: //go:extern requires a function declaration without a body", fd.Pos())
					}
					if fd.Recv != nil {
						return nil, nil, fmt.Errorf("go2cpp: %v: //go:extern cannot be used on methods", fd.Pos())
					}
					externs[obj] = true
				}
				if hasDirective(fd, "go:export") {
					if fd.Body == nil {
						return nil, nil, fmt.Errorf("go2cpp: %v: //go:export requires a function with a body", fd.Pos())
					}
					if fd.Recv != nil {
						return nil, nil, fmt.Errorf("go2cpp: %v: //go:export cannot be used on methods", fd.Pos())
					}
					exports[obj] = true
				}
			}
		}
	}
	return externs, exports, nil
}

// hasDirective reports whether a function doc comment contains name.
func hasDirective(fd *ast.FuncDecl, name string) bool {
	if fd.Doc == nil {
		return false
	}
	for _, c := range fd.Doc.List {
		text := strings.TrimSpace(strings.TrimPrefix(c.Text, "//"))
		if strings.HasPrefix(text, name) {
			return true
		}
	}
	return false
}

// scanLinkFlags collects extra linker flags from //go:link directives, for
// example "//go:link -lraylib". The flags are appended to the C++ compiler
// command line.
func scanLinkFlags(units []*packageUnit) []string {
	var flags []string
	for _, u := range units {
		for _, f := range u.files {
			for _, group := range f.Comments {
				for _, c := range group.List {
					text := strings.TrimSpace(strings.TrimPrefix(c.Text, "//"))
					if strings.HasPrefix(text, "go:link ") {
						flags = append(flags, strings.Fields(strings.TrimPrefix(text, "go:link"))...)
					}
				}
			}
		}
	}
	return flags
}
