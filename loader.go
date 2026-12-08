package main

// Package loading and type checking for the v2 typed frontend.
//
// The main input is a single Go file. Imports are resolved in two
// categories: local packages (directories with .go files, resolved from the
// module root or relative to the importing file) are parsed and type checked
// recursively, while everything else is delegated to the standard library
// importer (export data, with a source importer fallback).
//
// Each loaded package is kept as a packageUnit: its AST files, its
// go/types.Info maps and its types.Package. Units are ordered dependencies
// first; the main file is always last.

import (
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// packageUnit is one type checked Go package.
type packageUnit struct {
	pkg   *types.Package
	path  string // import path
	dir   string // directory on disk ("" for the main file of stdin input)
	files []*ast.File
	info  *types.Info
}

// loader parses and type checks the main file and its local imports.
type loader struct {
	fset       *token.FileSet
	baseDir    string
	modulePath string
	moduleDir  string
	hasModule  bool
	std        types.Importer
	units      []*packageUnit
	byDir      map[string]*packageUnit
	inProgress map[string]bool
}

func newLoader(fset *token.FileSet, baseDir string) *loader {
	modulePath, moduleDir, hasModule := findModule(baseDir)
	return &loader{
		fset:       fset,
		baseDir:    baseDir,
		modulePath: modulePath,
		moduleDir:  moduleDir,
		hasModule:  hasModule,
		byDir:      map[string]*packageUnit{},
		inProgress: map[string]bool{},
	}
}

// newTypeInfo returns the go/types.Info maps the emitter needs.
func newTypeInfo() *types.Info {
	return &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Implicits:  map[ast.Node]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
		Scopes:     map[ast.Node]*types.Scope{},
		Instances:  map[*ast.Ident]types.Instance{},
	}
}

// Import implements types.Importer. Local package paths are loaded from
// disk, everything else comes from the standard library importer.
func (l *loader) Import(path string) (*types.Package, error) {
	if path == "C" {
		return nil, fmt.Errorf("cgo (import \"C\") is not supported; use //go:extern declarations instead")
	}
	if dir, ok := resolvePackageDir(path, l.baseDir, l.modulePath, l.moduleDir, l.hasModule); ok {
		return l.loadDir(dir, path)
	}
	if l.std == nil {
		l.std = importer.Default()
	}
	pkg, err := l.std.Import(path)
	if err == nil {
		return pkg, nil
	}
	// Fallback: type check the standard library package from source.
	src := importer.ForCompiler(l.fset, "source", nil)
	return src.Import(path)
}

// loadDir parses and type checks all non-test Go files in dir.
func (l *loader) loadDir(dir, importPath string) (*types.Package, error) {
	if u, ok := l.byDir[dir]; ok {
		return u.pkg, nil
	}
	if l.inProgress[dir] {
		return nil, fmt.Errorf("go2cpp: import cycle involving %s", dir)
	}
	l.inProgress[dir] = true
	defer delete(l.inProgress, dir)

	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var filenames []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		filenames = append(filenames, filepath.Join(dir, name))
	}
	sort.Strings(filenames)
	var files []*ast.File
	for _, filename := range filenames {
		f, err := parser.ParseFile(l.fset, filename, nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		if err := validateFile(l.fset, f); err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("go2cpp: no Go files in %s", dir)
	}
	return l.check(importPath, dir, files)
}

// check type checks one package and appends it to the unit list.
func (l *loader) check(importPath, dir string, files []*ast.File) (*types.Package, error) {
	info := newTypeInfo()
	var errs []string
	conf := types.Config{
		Importer: l,
		Error: func(err error) {
			errs = append(errs, err.Error())
		},
	}
	pkg, err := conf.Check(importPath, l.fset, files, info)
	if err != nil {
		if len(errs) == 0 {
			errs = append(errs, err.Error())
		}
		return nil, fmt.Errorf("go2cpp: type checking failed:\n%s", strings.Join(errs, "\n"))
	}
	unit := &packageUnit{pkg: pkg, path: importPath, dir: dir, files: files, info: info}
	l.byDir[dir] = unit
	l.units = append(l.units, unit)
	return pkg, nil
}

// loadMainFile parses and type checks the input file (and, through Import,
// every local package it depends on). The main unit is appended last.
func (l *loader) loadMainFile(filename string, src []byte) (*packageUnit, error) {
	f, err := parser.ParseFile(l.fset, filename, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	if err := validateFile(l.fset, f); err != nil {
		return nil, err
	}
	dir := "."
	if filename != "" {
		dir = filepath.Dir(filename)
	}
	l.baseDir = dir
	if _, err := l.check(f.Name.Name, dir, []*ast.File{f}); err != nil {
		return nil, err
	}
	return l.units[len(l.units)-1], nil
}

// validateFile rejects Go constructs the v2 compiler does not support:
// generics, goroutines, channels, select and cgo imports. Errors are clear
// compile-time diagnostics instead of broken generated C++.
func validateFile(fset *token.FileSet, f *ast.File) error {
	var found error
	report := func(pos token.Pos, format string, args ...interface{}) {
		if found == nil {
			found = fmt.Errorf("go2cpp: %s: %s", fset.Position(pos), fmt.Sprintf(format, args...))
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.ChanType:
			report(node.Pos(), "channels are not supported")
		case *ast.GoStmt:
			report(node.Pos(), "goroutines (go statements) are not supported")
		case *ast.SendStmt:
			report(node.Pos(), "channel sends are not supported")
		case *ast.SelectStmt:
			report(node.Pos(), "select statements are not supported")
		case *ast.FuncDecl:
			if node.Type.TypeParams != nil {
				report(node.Pos(), "generics are not supported")
			}
		case *ast.TypeSpec:
			if node.TypeParams != nil {
				report(node.Pos(), "generics are not supported")
			}
		case *ast.ImportSpec:
			if node.Path.Value == `"C"` {
				report(node.Pos(), "cgo is not supported; use //go:extern declarations instead")
			}
		}
		return found == nil
	})
	return found
}

// --- module and package path resolution ---

var moduleLineRe = regexp.MustCompile(`^module\s+(\S+)`)

// findModule walks upwards from startDir until a go.mod is found.
func findModule(startDir string) (string, string, bool) {
	dir := startDir
	for {
		data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if err == nil {
			for _, line := range strings.Split(string(data), "\n") {
				if m := moduleLineRe.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
					return m[1], dir, true
				}
			}
			return "", dir, false
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", "", false
		}
		dir = parent
	}
}

// isGoPackageDir reports whether dir exists and contains .go files.
func isGoPackageDir(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".go") {
			return true
		}
	}
	return false
}

// resolvePackageDir maps an import path to a local directory with .go files.
func resolvePackageDir(importPath, fileDir, modulePath, moduleDir string, hasModule bool) (string, bool) {
	if hasModule && modulePath != "" && strings.HasPrefix(importPath, modulePath+"/") {
		rel := strings.TrimPrefix(importPath, modulePath+"/")
		dir := filepath.Join(moduleDir, filepath.FromSlash(rel))
		if isGoPackageDir(dir) {
			return dir, true
		}
	}
	dir := filepath.Join(fileDir, filepath.FromSlash(importPath))
	if isGoPackageDir(dir) {
		return dir, true
	}
	return "", false
}
