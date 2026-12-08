package main

// The emitter turns type checked Go ASTs into a single C++20 translation
// unit. It works per packageUnit, with go/types.Info providing full type
// information for every expression, so names are resolved by object
// identity instead of text rewriting.
//
// Generated program layout:
//
//   1. #include block + C++ runtime (runtime.go)
//   2. forward declarations (structs, interface itab structs)
//   3. interface structs and type aliases
//   4. struct definitions in dependency order (each with a _str method)
//   5. interface itab struct definitions
//   6. extern "C" declarations (//go:extern)
//   7. function prototypes
//   8. function definitions
//   9. global variables (zeroed) and extern "C" export wrappers
//  10. interface itab instances and thunks
//  11. package init functions (variable initializers + user init())
//  12. int main(): GC_INIT, package inits in dependency order, user main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strconv"
	"strings"
)

// funcContext is the state of the function (or func literal) being emitted.
type funcContext struct {
	sig      *types.Signature
	results  []types.Object // named results by index (nil when unnamed)
	setup    []string       // lines to emit after the opening brace
	hasDefer bool
	isMain   bool
}

// branchTarget is one breakable/continuable statement (loop or switch).
type branchTarget struct {
	goLabel    string // label of the enclosing Go statement, if any
	breakTo    string
	continueTo string // empty for switch
}

// itabKey identifies a generated interface table instance.
type itabKey struct {
	concrete types.Type
	iface    types.Type
}

// ifaceInfo describes the generated C++ representation of an interface.
type ifaceInfo struct {
	typ      types.Type
	cppName  string
	itabName string
	methods  []*types.Func
	isEmpty  bool
	isError  bool
}

// typeDef is one named or anonymous type that needs a C++ declaration.
type typeDef struct {
	obj  *types.TypeName // nil for anonymous structs
	typ  types.Type
	spec *ast.TypeSpec
	unit *packageUnit
	anon bool
}

type emitter struct {
	fset     *token.FileSet
	units    []*packageUnit
	mainUnit *packageUnit

	names    map[types.Object]string
	prefixes map[*types.Package]string
	externs  map[types.Object]bool
	exports  map[types.Object]bool

	unit *packageUnit
	info *types.Info
	fn   *funcContext
	want types.Type // expected type for nil and elided literals

	indent int
	buf    strings.Builder

	localUsed  map[string]int
	heapVars   map[types.Object]bool
	branches   []branchTarget
	tmpCount   int
	labelCount int
	deferCount int

	ifaces    map[types.Type]*ifaceInfo
	ifaceList []*ifaceInfo
	itabs     map[itabKey]bool
	itabOrder []itabKey

	anonStructs map[string]string // TypeString -> generated C++ name
	anonOrder   []types.Type      // anonymous struct types, in registration order
	anonCount   int

	errors []string
}

// emitProgram transpiles all loaded units into one C++ translation unit.
func emitProgram(fset *token.FileSet, units []*packageUnit, mainUnit *packageUnit, externs, exports map[types.Object]bool) (string, error) {
	e := &emitter{
		fset:        fset,
		units:       units,
		mainUnit:    mainUnit,
		names:       map[types.Object]string{},
		prefixes:    map[*types.Package]string{},
		externs:     externs,
		exports:     exports,
		localUsed:   map[string]int{},
		heapVars:    map[types.Object]bool{},
		ifaces:      map[types.Type]*ifaceInfo{},
		itabs:       map[itabKey]bool{},
		anonStructs: map[string]string{},
	}
	e.collectNames()
	e.markHeapVars()

	e.buf.WriteString(runtimeCpp)
	e.buf.WriteString("\n")

	e.emitTypes()
	e.emitConsts()
	e.emitExterns()
	e.emitGlobals()
	e.emitProtos()
	// Function bodies request interface tables, so they are emitted first
	// into a buffer and the table instances are spliced in before them.
	funcsText := e.capture(func() { e.emitFuncs() })
	e.emitItabs()
	e.buf.WriteString(funcsText)
	e.emitExports()
	e.emitInits()
	e.emitMain()

	if len(e.errors) > 0 {
		return "", fmt.Errorf("%s", strings.Join(e.errors, "\n"))
	}
	return e.buf.String(), nil
}

// errorf records a compile error at a source position.
func (e *emitter) errorf(pos token.Pos, format string, args ...interface{}) {
	where := ""
	if pos.IsValid() && e.fset != nil {
		where = e.fset.Position(pos).String() + ": "
	}
	e.errors = append(e.errors, where+fmt.Sprintf(format, args...))
}

// line appends one indented line.
func (e *emitter) line(format string, args ...interface{}) {
	for i := 0; i < e.indent; i++ {
		e.buf.WriteString("    ")
	}
	fmt.Fprintf(&e.buf, format, args...)
	e.buf.WriteByte('\n')
}

// capture runs f while redirecting the output into a fresh buffer, and
// returns what f wrote.
func (e *emitter) capture(f func()) string {
	saved := e.buf
	savedIndent := e.indent
	e.buf = strings.Builder{}
	e.indent = 0
	f()
	out := e.buf.String()
	e.buf = saved
	e.indent = savedIndent
	return out
}

// collectNames assigns a C++ name to every package-level object.
func (e *emitter) collectNames() {
	used := map[string]bool{}
	for _, u := range e.units {
		prefix := cppIdent(u.pkg.Name())
		if used[prefix] {
			for i := 2; ; i++ {
				candidate := prefix + strconv.Itoa(i)
				if !used[candidate] {
					prefix = candidate
					break
				}
			}
		}
		used[prefix] = true
		e.prefixes[u.pkg] = prefix
	}
	for _, u := range e.units {
		prefix := e.prefixes[u.pkg]
		for _, name := range u.pkg.Scope().Names() {
			obj := u.pkg.Scope().Lookup(name)
			if e.externs[obj] {
				e.names[obj] = obj.Name()
				continue
			}
			e.names[obj] = prefix + "_" + cppIdent(name)
			// Methods are not in the package scope; name them after their
			// receiver type so selections resolve to a C++ function.
			if tn, ok := obj.(*types.TypeName); ok {
				if named, ok := tn.Type().(*types.Named); ok {
					for i := 0; i < named.NumMethods(); i++ {
						m := named.Method(i)
						e.names[m] = prefix + "_" + cppIdent(tn.Name()) + "_" + cppIdent(m.Name())
					}
				}
			}
		}
	}
}

// markHeapVars finds local variables whose address is taken, so their
// declarations can be placed on the GC heap (Go escape semantics for the
// common case).
func (e *emitter) markHeapVars() {
	for _, u := range e.units {
		for _, f := range u.files {
			ast.Inspect(f, func(n ast.Node) bool {
				un, ok := n.(*ast.UnaryExpr)
				if !ok || un.Op != token.AND {
					return true
				}
				id, ok := un.X.(*ast.Ident)
				if !ok {
					return true
				}
				if obj := u.info.Uses[id]; obj != nil {
					if _, isVar := obj.(*types.Var); isVar {
						e.heapVars[obj] = true
					}
				}
				return true
			})
		}
	}
}

// cppKeywords is the set of C++ keywords that need escaping when a Go
// identifier is reused as a C++ identifier.
var cppKeywords = map[string]bool{
	"alignas": true, "alignof": true, "and": true, "and_eq": true, "asm": true,
	"auto": true, "bitand": true, "bitor": true, "bool": true, "break": true,
	"case": true, "catch": true, "char": true, "char8_t": true, "char16_t": true,
	"char32_t": true, "class": true, "compl": true, "concept": true, "const": true,
	"consteval": true, "constexpr": true, "constinit": true, "const_cast": true,
	"continue": true, "co_await": true, "co_return": true, "co_yield": true,
	"decltype": true, "default": true, "delete": true, "do": true, "double": true,
	"dynamic_cast": true, "else": true, "enum": true, "explicit": true, "export": true,
	"extern": true, "false": true, "float": true, "for": true, "friend": true,
	"goto": true, "if": true, "inline": true, "int": true, "long": true, "mutable": true,
	"namespace": true, "new": true, "noexcept": true, "not": true, "not_eq": true,
	"nullptr": true, "operator": true, "or": true, "or_eq": true, "private": true,
	"protected": true, "public": true, "register": true, "reinterpret_cast": true,
	"requires": true, "return": true, "short": true, "signed": true, "sizeof": true,
	"static": true, "static_assert": true, "static_cast": true, "struct": true,
	"switch": true, "template": true, "this": true, "thread_local": true, "throw": true,
	"true": true, "try": true, "typedef": true, "typeid": true, "typename": true,
	"union": true, "unsigned": true, "using": true, "virtual": true, "void": true,
	"volatile": true, "wchar_t": true, "while": true, "xor": true, "xor_eq": true,
	"main": true, // keep user symbols away from the C entry point
}

// cppIdent sanitizes a Go identifier for C++.
func cppIdent(name string) string {
	if cppKeywords[name] {
		return name + "_"
	}
	return name
}

// typeMangle returns a C++-identifier-safe encoding of a Go type.
func (e *emitter) typeMangle(t types.Type) string {
	s := types.TypeString(t, func(p *types.Package) string {
		if p == nil {
			return ""
		}
		return p.Name()
	})
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

// cppType maps a Go type to its C++ representation.
func (e *emitter) cppType(t types.Type) string {
	switch u := t.(type) {
	case *types.Basic:
		switch u.Kind() {
		case types.Bool:
			return "bool"
		case types.Int:
			return "std::int64_t"
		case types.Int8:
			return "std::int8_t"
		case types.Int16:
			return "std::int16_t"
		case types.Int32:
			return "std::int32_t"
		case types.Int64:
			return "std::int64_t"
		case types.Uint:
			return "std::uint64_t"
		case types.Uint8:
			return "std::uint8_t"
		case types.Uint16:
			return "std::uint16_t"
		case types.Uint32:
			return "std::uint32_t"
		case types.Uint64:
			return "std::uint64_t"
		case types.Uintptr:
			return "std::uintptr_t"
		case types.Float32:
			return "float"
		case types.Float64:
			return "double"
		case types.String:
			return "std::string"
		case types.UnsafePointer:
			return "void*"
		case types.UntypedBool:
			return "bool"
		case types.UntypedInt:
			return "std::int64_t"
		case types.UntypedRune:
			return "std::int32_t"
		case types.UntypedFloat:
			return "double"
		case types.UntypedString:
			return "std::string"
		case types.UntypedNil:
			return "std::nullptr_t"
		default:
			e.errorf(token.NoPos, "unsupported basic type %s", u)
			return "/* unsupported */ int"
		}
	case *types.Pointer:
		return e.cppType(u.Elem()) + "*"
	case *types.Slice:
		return "go_slice<" + e.cppType(u.Elem()) + ">"
	case *types.Array:
		return "std::array<" + e.cppType(u.Elem()) + ", " + strconv.FormatInt(u.Len(), 10) + ">"
	case *types.Map:
		return "std::unordered_map<" + e.cppType(u.Key()) + ", " + e.cppType(u.Elem()) + ">"
	case *types.Chan:
		e.errorf(token.NoPos, "channels are not supported")
		return "/* chan */ int"
	case *types.Signature:
		return "std::function<" + e.cppType(u.Results()) + "(" + e.cppType(u.Params()) + ")>"
	case *types.Struct:
		return e.anonStructName(u)
	case *types.Interface:
		if info := e.ifaceInfoFor(u); info != nil {
			return info.cppName
		}
		return "/* interface */ int"
	case *types.Tuple:
		if u.Len() == 0 {
			return "void"
		}
		if u.Len() == 1 {
			return e.cppType(u.At(0).Type())
		}
		var parts []string
		for i := 0; i < u.Len(); i++ {
			parts = append(parts, e.cppType(u.At(i).Type()))
		}
		return "std::tuple<" + strings.Join(parts, ", ") + ">"
	case *types.Named:
		return e.namedTypeName(u)
	case *types.Alias:
		return e.cppType(types.Unalias(u))
	case *types.TypeParam:
		e.errorf(token.NoPos, "generics are not supported")
		return "/* type param */ int"
	default:
		e.errorf(token.NoPos, "unsupported type %T (%s)", t, t)
		return "/* unsupported */ int"
	}
}

// namedTypeName returns the C++ name of a named type.
func (e *emitter) namedTypeName(t *types.Named) string {
	obj := t.Obj()
	if obj.Pkg() == nil && obj.Name() == "error" {
		return "iface_error"
	}
	if name, ok := e.names[obj]; ok {
		return name
	}
	name := cppIdent(obj.Name())
	e.names[obj] = name
	return name
}

// anonStructKey is the structural identity used to deduplicate anonymous
// struct types.
func anonStructKey(st *types.Struct) string {
	return types.TypeString(st, func(p *types.Package) string {
		if p == nil {
			return ""
		}
		return p.Name()
	})
}

// anonStructName registers (or returns) the generated name of an anonymous
// struct type.
func (e *emitter) anonStructName(st *types.Struct) string {
	key := anonStructKey(st)
	if name, ok := e.anonStructs[key]; ok {
		return name
	}
	name := fmt.Sprintf("_anon_struct_%d", e.anonCount)
	e.anonCount++
	e.anonStructs[key] = name
	e.anonOrder = append(e.anonOrder, st)
	return name
}

// ifaceInfoFor returns (creating on demand) the interface description for a
// Go interface type.
func (e *emitter) ifaceInfoFor(t types.Type) *ifaceInfo {
	key := t
	if named, ok := t.(*types.Named); ok {
		if named.Obj().Pkg() == nil && named.Obj().Name() == "error" {
			info := &ifaceInfo{
				typ:      t,
				cppName:  "iface_error",
				itabName: "itab_error",
				methods:  []*types.Func{types.NewFunc(token.NoPos, nil, "Error", types.NewSignatureType(nil, nil, nil, nil, types.NewTuple(types.NewVar(token.NoPos, nil, "", types.Typ[types.String])), false))},
				isError:  true,
			}
			e.ifaces[key] = info
			return info
		}
		key = named
	}
	if info, ok := e.ifaces[key]; ok {
		return info
	}
	var iface *types.Interface
	switch u := t.(type) {
	case *types.Named:
		iface, _ = u.Underlying().(*types.Interface)
	case *types.Interface:
		iface = u
	}
	if iface == nil {
		e.errorf(token.NoPos, "not an interface type: %s", t)
		return nil
	}
	info := &ifaceInfo{typ: t}
	for i := 0; i < iface.NumMethods(); i++ {
		m := iface.Method(i)
		info.methods = append(info.methods, m)
	}
	if iface.NumMethods() == 0 {
		info.isEmpty = true
		info.itabName = "itab_empty"
		info.cppName = "iface_empty"
	} else {
		base := e.ifaceBaseName(t)
		info.itabName = "_itab_" + base
		info.cppName = "_iface_" + base
	}
	e.ifaces[key] = info
	e.ifaceList = append(e.ifaceList, info)
	return info
}

// ifaceBaseName is the mangled base name used for the generated interface
// structs of a named or anonymous interface type.
func (e *emitter) ifaceBaseName(t types.Type) string {
	if named, ok := t.(*types.Named); ok {
		if name, ok := e.names[named.Obj()]; ok {
			return name
		}
		return cppIdent(named.Obj().Name())
	}
	return "anon_" + e.typeMangle(t)
}

// isInterface reports whether t's underlying type is an interface.
func isInterface(t types.Type) bool {
	if t == nil {
		return false
	}
	_, ok := t.Underlying().(*types.Interface)
	return ok
}

// isErrorType reports whether t is the predeclared error interface.
func isErrorType(t types.Type) bool {
	named, ok := types.Unalias(t).(*types.Named)
	return ok && named.Obj().Pkg() == nil && named.Obj().Name() == "error"
}

// typeOf returns the recorded type of an expression in the current unit.
func (e *emitter) typeOf(x ast.Expr) types.Type {
	if tv, ok := e.info.Types[x]; ok {
		return tv.Type
	}
	return nil
}

// --- type section ---

// emitTypes emits forward declarations, interface structs, aliases and
// struct definitions in dependency order.
func (e *emitter) emitTypes() {
	e.collectIfaces()
	defs := e.collectTypeDefs()

	// Forward declarations
	seen := map[string]bool{}
	for _, d := range defs {
		if d.spec != nil && isStructSpec(d.spec) {
			name := e.names[d.obj]
			if !seen[name] {
				seen[name] = true
				e.line("struct %s;", name)
			}
		}
	}
	for _, t := range e.anonOrder {
		name := e.anonStructName(t.(*types.Struct))
		if !seen[name] {
			seen[name] = true
			e.line("struct %s;", name)
		}
	}
	for _, info := range e.ifaceList {
		if !info.isEmpty && !info.isError {
			e.line("struct %s;", info.itabName)
		}
	}

	// Interface structs and aliases
	for i := 0; i < len(e.ifaceList); i++ {
		info := e.ifaceList[i]
		if info.isEmpty || info.isError {
			if named, ok := info.typ.(*types.Named); ok && !info.isError {
				e.line("using %s = iface_empty;", e.names[named.Obj()])
			}
			continue
		}
		e.line("struct %s {", info.cppName)
		e.indent++
		e.line("using itab_type = %s;", info.itabName)
		e.line("void* data = nullptr;")
		e.line("const %s* tab = nullptr;", info.itabName)
		e.line("std::string _str() const;")
		e.indent--
		e.line("};")
		if named, ok := info.typ.(*types.Named); ok {
			e.line("using %s = %s;", e.names[named.Obj()], info.cppName)
		}
	}

	// Aliases for named non-struct types
	for _, d := range defs {
		if d.anon || d.spec == nil {
			continue
		}
		if isStructSpec(d.spec) || isInterfaceSpec(d.spec) {
			continue
		}
		name := e.names[d.obj]
		var target types.Type
		if tv, ok := d.unit.info.Types[d.spec.Type]; ok {
			target = tv.Type
		}
		if target == nil {
			continue
		}
		e.line("using %s = %s;", name, e.cppType(target))
	}

	// Struct definitions in dependency order (named and anonymous)
	structs := e.structDefs(defs)
	emitted := map[string]bool{}
	for _, d := range structs {
		var st *types.Struct
		var name string
		if d.anon {
			st = d.typ.(*types.Struct)
			name = e.anonStructName(st)
		} else {
			st, _ = d.typ.Underlying().(*types.Struct)
			name = e.names[d.obj]
		}
		if st == nil || emitted[name] {
			continue
		}
		emitted[name] = true
		e.emitStructDef(name, st)
	}

	// Full itab structs (method pointer signatures need complete types) and
	// out-of-line _str definitions for the interface structs.
	for i := 0; i < len(e.ifaceList); i++ {
		info := e.ifaceList[i]
		if info.isEmpty || info.isError {
			continue
		}
		e.line("struct %s {", info.itabName)
		e.indent++
		e.line("const char* name;")
		e.line("const void* type_id;")
		e.line("std::string (*str)(void*);")
		for mi, m := range info.methods {
			msig := m.Type().(*types.Signature)
			params := []string{"void*"}
			for j := 0; j < msig.Params().Len(); j++ {
				params = append(params, e.cppType(msig.Params().At(j).Type()))
			}
			e.line("%s (*m%d)(%s);", e.cppType(msig.Results()), mi, strings.Join(params, ", "))
		}
		e.indent--
		e.line("};")
		e.line("inline std::string %s::_str() const { return tab != nullptr ? tab->str(data) : \"<nil>\"; }", info.cppName)
	}
}

// collectIfaces registers every interface type that appears in the program,
// so their C++ structs are all declared in the type section.
func (e *emitter) collectIfaces() {
	for _, u := range e.units {
		for _, tv := range u.info.Types {
			if tv.Type != nil && isInterface(tv.Type) {
				e.ifaceInfoFor(tv.Type)
			}
		}
	}
}

func isStructSpec(spec *ast.TypeSpec) bool {
	_, ok := spec.Type.(*ast.StructType)
	return ok
}

func isInterfaceSpec(spec *ast.TypeSpec) bool {
	_, ok := spec.Type.(*ast.InterfaceType)
	return ok
}

// collectTypeDefs gathers named type declarations from all units and
// anonymous structs from the recorded expression types.
func (e *emitter) collectTypeDefs() []*typeDef {
	var defs []*typeDef
	for _, u := range e.units {
		e.unit = u
		e.info = u.info
		for _, f := range u.files {
			for _, decl := range f.Decls {
				gd, ok := decl.(*ast.GenDecl)
				if !ok || gd.Tok != token.TYPE {
					continue
				}
				for _, spec := range gd.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					obj, _ := u.info.Defs[ts.Name].(*types.TypeName)
					if obj == nil {
						continue
					}
					defs = append(defs, &typeDef{obj: obj, typ: obj.Type(), spec: ts, unit: u})
				}
			}
			// Anonymous structs from expression types
			for _, tv := range u.info.Types {
				st, ok := tv.Type.(*types.Struct)
				if !ok {
					continue
				}
				key := anonStructKey(st)
				if _, exists := e.anonStructs[key]; exists {
					continue
				}
				e.anonStructName(st)
				defs = append(defs, &typeDef{typ: st, anon: true, unit: u})
			}
		}
	}
	return defs
}

// structDefs topologically sorts struct definitions by value dependencies.
func (e *emitter) structDefs(defs []*typeDef) []*typeDef {
	byType := map[types.Type]*typeDef{}
	var all []*typeDef
	for _, d := range defs {
		if d.anon {
			all = append(all, d)
			continue
		}
		if _, ok := d.typ.Underlying().(*types.Struct); ok && d.spec != nil && isStructSpec(d.spec) {
			byType[d.typ] = d
			all = append(all, d)
		}
	}
	// map from type identity to def: named types by their types.Type, anon
	// structs by string key
	anonByKey := map[string]*typeDef{}
	for _, d := range all {
		if d.anon {
			st := d.typ.(*types.Struct)
			anonByKey[types.TypeString(st, nil)] = d
		}
	}
	resolve := func(t types.Type) *typeDef {
		if d, ok := byType[t]; ok {
			return d
		}
		if st, ok := t.(*types.Struct); ok {
			return anonByKey[types.TypeString(st, nil)]
		}
		return nil
	}

	var sorted []*typeDef
	state := map[*typeDef]int{} // 0 unvisited, 1 in progress, 2 done
	var visit func(d *typeDef)
	visit = func(d *typeDef) {
		if state[d] == 2 {
			return
		}
		if state[d] == 1 {
			return // recursive through a value path: invalid Go, C++ will error
		}
		state[d] = 1
		var st *types.Struct
		if d.anon {
			st = d.typ.(*types.Struct)
		} else {
			st, _ = d.typ.Underlying().(*types.Struct)
		}
		if st != nil {
			for i := 0; i < st.NumFields(); i++ {
				e.valueDeps(st.Field(i).Type(), func(dep types.Type) {
					if dd := resolve(dep); dd != nil {
						visit(dd)
					}
				})
			}
		}
		state[d] = 2
		sorted = append(sorted, d)
	}
	for _, d := range all {
		visit(d)
	}
	return sorted
}

// valueDeps calls add for every struct type that must be complete before t
// can be used by value.
func (e *emitter) valueDeps(t types.Type, add func(types.Type)) {
	switch u := t.(type) {
	case *types.Named:
		if _, ok := u.Underlying().(*types.Struct); ok {
			add(u)
		}
		e.valueDeps(u.Underlying(), add)
	case *types.Struct:
		add(u)
	case *types.Array:
		e.valueDeps(u.Elem(), add)
	case *types.Alias:
		e.valueDeps(types.Unalias(u), add)
	case *types.Tuple:
		for i := 0; i < u.Len(); i++ {
			e.valueDeps(u.At(i).Type(), add)
		}
	}
}

// emitStructDef emits one C++ struct definition with a Go-style _str().
func (e *emitter) emitStructDef(name string, st *types.Struct) {
	e.line("struct %s {", name)
	e.indent++
	if st.NumFields() == 0 {
		e.line("std::string _str() const { return \"{}\"; }")
	} else {
		seen := map[string]bool{}
		for i := 0; i < st.NumFields(); i++ {
			field := st.Field(i)
			fname := fieldCppName(st, i)
			seen[fname] = true
			e.line("%s %s{};", e.cppType(field.Type()), fname)
		}
		e.line("std::string _str() const {")
		e.indent++
		e.line("std::string out = \"{\";")
		for i := 0; i < st.NumFields(); i++ {
			if i > 0 {
				e.line("out += \" \";")
			}
			e.line("out += go_format(this->%s);", fieldCppName(st, i))
		}
		e.line("out += \"}\";")
		e.line("return out;")
		e.indent--
		e.line("}")
	}
	e.indent--
	e.line("};")
}

// emitConsts emits package-level constant declarations.
func (e *emitter) emitConsts() {
	for _, u := range e.units {
		e.unit = u
		e.info = u.info
		for _, f := range u.files {
			for _, decl := range f.Decls {
				gd, ok := decl.(*ast.GenDecl)
				if !ok || gd.Tok != token.CONST {
					continue
				}
				for _, spec := range gd.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for _, id := range vs.Names {
						obj, _ := u.info.Defs[id].(*types.Const)
						if obj == nil || id.Name == "_" {
							continue
						}
						name := e.names[obj]
						val := e.constantExpr(obj.Val(), obj.Type())
						if basic, ok := obj.Type().Underlying().(*types.Basic); ok && basic.Info()&types.IsString != 0 {
							e.line("inline const std::string %s = %s;", name, val)
						} else if basic != nil && basic.Info()&types.IsBoolean == 0 && basic.Info()&types.IsNumeric == 0 {
							e.line("inline const %s %s = %s;", e.cppType(obj.Type()), name, val)
						} else {
							e.line("constexpr %s %s = %s;", e.cppType(obj.Type()), name, val)
						}
					}
				}
			}
		}
	}
}

// constantExpr renders a go/constant value as a C++ literal.
func (e *emitter) constantExpr(v constant.Value, t types.Type) string {
	if v == nil {
		return e.zeroValue(t)
	}
	switch v.Kind() {
	case constant.Bool:
		if constant.BoolVal(v) {
			return "true"
		}
		return "false"
	case constant.String:
		return strconv.Quote(constant.StringVal(v))
	case constant.Int:
		return v.ExactString()
	case constant.Float:
		return v.String()
	case constant.Complex:
		e.errorf(token.NoPos, "complex constants are not supported")
		return "0"
	default:
		return "0"
	}
}

// emitGlobals emits zero-initialized global variable declarations.
func (e *emitter) emitGlobals() {
	for _, u := range e.units {
		for _, f := range u.files {
			for _, decl := range f.Decls {
				gd, ok := decl.(*ast.GenDecl)
				if !ok || gd.Tok != token.VAR {
					continue
				}
				for _, spec := range gd.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for _, id := range vs.Names {
						obj, _ := u.info.Defs[id].(*types.Var)
						if obj == nil || id.Name == "_" {
							continue
						}
						e.line("%s %s{};", e.cppType(obj.Type()), e.names[obj])
					}
				}
			}
		}
	}
}

// emitExterns emits extern "C" declarations for //go:extern functions.
func (e *emitter) emitExterns() {
	for _, u := range e.units {
		e.unit = u
		e.info = u.info
		for _, f := range u.files {
			for _, decl := range f.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Recv != nil || fd.Body != nil {
					continue
				}
				obj, _ := u.info.Defs[fd.Name].(*types.Func)
				if obj == nil || !e.externs[obj] {
					continue
				}
				e.emitExternDecl(fd, obj)
			}
		}
	}
}

// emitExternDecl writes one extern "C" prototype using C-friendly types.
func (e *emitter) emitExternDecl(fd *ast.FuncDecl, obj *types.Func) {
	sig := obj.Type().(*types.Signature)
	var params []string
	for i := 0; i < sig.Params().Len(); i++ {
		p := sig.Params().At(i)
		params = append(params, e.externType(p.Type())+" "+cppIdent(p.Name()))
	}
	ret := e.externType(sig.Results())
	if sig.Results().Len() == 0 {
		ret = "void"
	}
	e.line("extern \"C\" %s %s(%s);", ret, obj.Name(), strings.Join(params, ", "))
}

// externType maps Go types to C-friendly types at the FFI boundary.
// In extern declarations Go int/uint map to C int/unsigned int; use
// int64/uint64 for 64-bit values. Go string maps to const char*.
func (e *emitter) externType(t types.Type) string {
	if t == nil {
		return "void"
	}
	if tuple, ok := t.(*types.Tuple); ok {
		if tuple.Len() == 1 {
			return e.externType(tuple.At(0).Type())
		}
	}
	switch u := t.(type) {
	case *types.Basic:
		switch u.Kind() {
		case types.Bool:
			return "bool"
		case types.Int:
			return "int"
		case types.Int8:
			return "std::int8_t"
		case types.Int16:
			return "std::int16_t"
		case types.Int32:
			return "std::int32_t"
		case types.Int64:
			return "std::int64_t"
		case types.Uint:
			return "unsigned int"
		case types.Uint8:
			return "unsigned char"
		case types.Uint16:
			return "std::uint16_t"
		case types.Uint32:
			return "std::uint32_t"
		case types.Uint64:
			return "std::uint64_t"
		case types.Uintptr:
			return "std::uintptr_t"
		case types.Float32:
			return "float"
		case types.Float64:
			return "double"
		case types.String:
			return "const char*"
		}
		return e.cppType(u)
	case *types.Pointer:
		if basic, ok := u.Elem().(*types.Basic); ok && basic.Kind() == types.Uint8 {
			return "char*"
		}
		return e.cppType(u)
	default:
		return e.cppType(t)
	}
}

// emitProtos emits function prototypes for every function and method.
func (e *emitter) emitProtos() {
	for _, u := range e.units {
		e.unit = u
		e.info = u.info
		for _, f := range u.files {
			for _, decl := range f.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				e.emitFuncSignature(fd, true)
			}
		}
	}
}

// emitFuncs emits the bodies of all functions and methods.
func (e *emitter) emitFuncs() {
	for _, u := range e.units {
		e.unit = u
		e.info = u.info
		for _, f := range u.files {
			for _, decl := range f.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				e.emitFunc(fd)
			}
		}
	}
}

// emitInits emits per-package initialization functions.
func (e *emitter) emitInits() {
	for _, u := range e.units {
		e.unit = u
		e.info = u.info
		prefix := e.prefixes[u.pkg]
		e.line("void %s_initvars();", prefix)
		e.line("void %s_init();", prefix)
		e.line("")
		// variable initializers
		e.line("void %s_initvars()", prefix)
		e.line("{")
		e.indent++
		e.emitVarInitializers(u)
		e.indent--
		e.line("}")
		e.line("")
		// user init() functions
		e.line("void %s_init()", prefix)
		e.line("{")
		e.indent++
		e.line("%s_initvars();", prefix)
		count := 0
		for _, f := range u.files {
			for _, decl := range f.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Name.Name != "init" || fd.Body == nil {
					continue
				}
				e.line("%s_init_%d();", prefix, count)
				count++
			}
		}
		e.indent--
		e.line("}")
		e.line("")
	}
}

// emitVarInitializers emits assignments for package-level variables with
// initializer expressions.
func (e *emitter) emitVarInitializers(u *packageUnit) {
	for _, f := range u.files {
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok || len(vs.Values) == 0 {
					continue
				}
				e.emitAssignValues(vs.Names, vs.Values, false)
			}
		}
	}
}

// emitAssignValues assigns initializer values to package-level variables.
func (e *emitter) emitAssignValues(names []*ast.Ident, values []ast.Expr, define bool) {
	if len(values) == 1 && e.isTupleExpr(values[0]) {
		t := e.tmpName()
		e.line("auto %s = %s;", t, e.expr(values[0]))
		for i, id := range names {
			if id.Name == "_" {
				continue
			}
			obj := e.info.Defs[id]
			if obj == nil {
				obj = e.info.Uses[id]
			}
			if obj == nil {
				continue
			}
			e.line("%s = std::get<%d>(%s);", e.names[obj], i, t)
		}
		return
	}
	for i, id := range names {
		if i >= len(values) || id.Name == "_" {
			continue
		}
		obj := e.info.Defs[id]
		if obj == nil {
			obj = e.info.Uses[id]
		}
		if obj == nil {
			continue
		}
		e.line("%s = %s;", e.names[obj], e.coerce(values[i], obj.Type()))
	}
}

// emitMain emits the C++ entry point.
func (e *emitter) emitMain() {
	e.line("int main()")
	e.line("{")
	e.indent++
	e.line("GC_INIT();")
	for _, u := range e.units {
		e.line("%s_init();", e.prefixes[u.pkg])
	}
	// call the user main function if the main package declares one
	if e.mainUnit != nil {
		if obj := e.mainUnit.pkg.Scope().Lookup("main"); obj != nil {
			if fn, ok := obj.(*types.Func); ok {
				e.line("%s();", e.names[fn])
			}
		}
	}
	e.line("return 0;")
	e.indent--
	e.line("}")
}
