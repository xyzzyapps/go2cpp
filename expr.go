package main

// Expression emission: Go expressions to C++ expressions, using go/types
// information to resolve identifiers, selections, conversions and builtins.

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strconv"
	"strings"
)

// stdlibCalls maps supported standard library functions to C++ shims.
var stdlibCalls = map[string]string{
	"fmt.Println":        "go_println",
	"fmt.Print":          "go_print",
	"fmt.Printf":         "go_printf",
	"fmt.Sprintf":        "go_sprintf",
	"fmt.Sprint":         "go_sprint",
	"fmt.Errorf":         "go_errorf",
	"strings.Contains":   "go_strings_contains",
	"strings.HasPrefix":  "go_strings_has_prefix",
	"strings.HasSuffix":  "go_strings_has_suffix",
	"strings.Index":      "go_strings_index",
	"strings.Join":       "go_strings_join",
	"strings.Replace":    "go_strings_replace",
	"strings.ReplaceAll": "go_strings_replace",
	"strings.Split":      "go_strings_split",
	"strings.SplitN":     "go_strings_split_n",
	"strings.TrimSpace":  "go_strings_trim_space",
	"strconv.Itoa":       "go_strconv_itoa",
	"strconv.Atoi":       "go_strconv_atoi",
	"strconv.ParseInt":   "go_strconv_parse_int",
	"os.Exit":            "go_exit",
	"time.Sleep":         "go_time_sleep",
	"errors.New":         "go_error_new",
	"math.Sqrt":          "std::sqrt",
	"math.Abs":           "std::abs",
	"math.Pow":           "std::pow",
	"math.Floor":         "std::floor",
	"math.Ceil":          "std::ceil",
}

// expr renders a Go expression as a C++ expression.
func (e *emitter) expr(x ast.Expr) string {
	if x == nil {
		return ""
	}
	// Constant expressions are folded to literals: this normalizes raw
	// strings, char literals, iota values and constant arithmetic like
	// "a" + "b" (which would not compile as C++ pointer addition).
	if tv, ok := e.info.Types[x]; ok && tv.Value != nil {
		return e.constantExpr(tv.Value, tv.Type)
	}
	switch x := x.(type) {
	case *ast.Ident:
		return e.exprIdent(x)
	case *ast.BasicLit:
		return e.basicLit(x)
	case *ast.CompositeLit:
		return e.exprComposite(x)
	case *ast.ParenExpr:
		return "(" + e.expr(x.X) + ")"
	case *ast.SelectorExpr:
		return e.exprSelector(x)
	case *ast.IndexExpr:
		return e.exprIndex(x)
	case *ast.SliceExpr:
		return e.exprSlice(x)
	case *ast.CallExpr:
		return e.exprCall(x)
	case *ast.StarExpr:
		return "(*" + e.expr(x.X) + ")"
	case *ast.UnaryExpr:
		return e.exprUnary(x)
	case *ast.BinaryExpr:
		return e.exprBinary(x)
	case *ast.FuncLit:
		return e.exprFuncLit(x)
	case *ast.TypeAssertExpr:
		return e.exprTypeAssert(x)
	case *ast.KeyValueExpr:
		return e.expr(x.Value)
	case *ast.BadExpr:
		e.errorf(x.Pos(), "bad expression")
		return "0"
	case *ast.Ellipsis:
		if x.Elt != nil {
			return e.cppType(e.typeOf(x.Elt))
		}
		return ""
	case *ast.ArrayType, *ast.MapType, *ast.StructType, *ast.InterfaceType, *ast.FuncType, *ast.ChanType:
		return e.cppType(e.typeOf(x))
	default:
		e.errorf(x.Pos(), "unsupported expression %T", x)
		return "0"
	}
}

// exprIdent renders an identifier through its go/types object.
func (e *emitter) exprIdent(id *ast.Ident) string {
	obj := e.info.Uses[id]
	if obj == nil {
		return cppIdent(id.Name)
	}
	switch o := obj.(type) {
	case *types.Nil:
		return e.nilValue(e.want)
	case *types.Const:
		if o.Pkg() == nil && (o.Name() == "true" || o.Name() == "false") {
			return o.Name()
		}
		return e.constantExpr(o.Val(), o.Type())
	case *types.Var:
		if isOsStream(o) {
			return osStreamName(o)
		}
		if _, ok := e.names[o]; ok {
			return e.localRef(o)
		}
		return cppIdent(o.Name())
	case *types.Func:
		if name, ok := e.names[o]; ok {
			return name
		}
		return cppIdent(o.Name())
	case *types.TypeName:
		return e.cppType(o.Type())
	case *types.Builtin:
		return o.Name()
	case *types.PkgName:
		return ""
	default:
		return cppIdent(id.Name)
	}
}

// isOsStream reports whether obj is os.Stdout/Stderr/Stdin.
func isOsStream(obj *types.Var) bool {
	if obj.Pkg() == nil || obj.Pkg().Name() != "os" {
		return false
	}
	switch obj.Name() {
	case "Stdout", "Stderr", "Stdin":
		return true
	}
	return false
}

// osStreamName maps os.Stdout/Stderr/Stdin to C++ streams.
func osStreamName(obj *types.Var) string {
	switch obj.Name() {
	case "Stdout":
		return "std::cout"
	case "Stderr":
		return "std::cerr"
	default:
		return "std::cin"
	}
}

// basicLit renders a literal, preferring the constant value recorded by
// go/types (it normalizes raw strings and char literals).
func (e *emitter) basicLit(lit *ast.BasicLit) string {
	tv, ok := e.info.Types[lit]
	if ok && tv.Value != nil {
		switch lit.Kind {
		case token.INT:
			return tv.Value.ExactString()
		case token.FLOAT:
			return tv.Value.String()
		case token.CHAR:
			return tv.Value.ExactString()
		case token.STRING:
			return strconv.Quote(constant.StringVal(tv.Value))
		}
	}
	return lit.Value
}

// exprComposite renders composite literals (structs, slices, arrays, maps).
func (e *emitter) exprComposite(lit *ast.CompositeLit) string {
	t := e.typeOf(lit)
	if t == nil {
		t = e.want
	}
	if t == nil {
		e.errorf(lit.Pos(), "could not determine composite literal type")
		return "0"
	}
	// map[K]V{...}
	if _, ok := t.Underlying().(*types.Map); ok {
		mt := t.Underlying().(*types.Map)
		var pairs []string
		for _, elt := range lit.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			pairs = append(pairs, "{"+e.coerce(kv.Key, mt.Key())+", "+e.coerce(kv.Value, mt.Elem())+"}")
		}
		return e.cppType(t) + "{" + strings.Join(pairs, ", ") + "}"
	}
	// slice / array
	if sl, ok := t.Underlying().(*types.Slice); ok {
		var elems []string
		for _, elt := range lit.Elts {
			elems = append(elems, e.coerce(elt, sl.Elem()))
		}
		return e.cppType(t) + "{" + strings.Join(elems, ", ") + "}"
	}
	if arr, ok := t.Underlying().(*types.Array); ok {
		var elems []string
		for _, elt := range lit.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				idx, _ := strconv.Atoi(e.expr(kv.Key))
				for len(elems) < idx {
					elems = append(elems, e.zeroValue(arr.Elem()))
				}
				elems = append(elems, e.coerce(kv.Value, arr.Elem()))
				continue
			}
			elems = append(elems, e.coerce(elt, arr.Elem()))
		}
		return e.cppType(t) + "{" + strings.Join(elems, ", ") + "}"
	}
	// struct
	st, ok := t.Underlying().(*types.Struct)
	if !ok {
		e.errorf(lit.Pos(), "unsupported composite literal type %s", t)
		return "0"
	}
	values := make([]string, st.NumFields())
	positional := 0
	for _, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			name := kv.Key.(*ast.Ident).Name
			idx := -1
			for i := 0; i < st.NumFields(); i++ {
				if st.Field(i).Name() == name {
					idx = i
					break
				}
			}
			if idx < 0 {
				e.errorf(elt.Pos(), "unknown field %s", name)
				continue
			}
			values[idx] = e.coerce(kv.Value, st.Field(idx).Type())
			continue
		}
		if positional < st.NumFields() {
			values[positional] = e.coerce(elt, st.Field(positional).Type())
			positional++
		}
	}
	for i := range values {
		if values[i] == "" {
			values[i] = e.zeroValue(st.Field(i).Type())
		}
	}
	return e.cppType(t) + "{" + strings.Join(values, ", ") + "}"
}

// exprSelector renders field accesses and package-qualified identifiers.
func (e *emitter) exprSelector(sel *ast.SelectorExpr) string {
	if s := e.info.Selections[sel]; s != nil {
		switch s.Kind() {
		case types.FieldVal:
			return e.fieldPath(e.expr(sel.X), e.typeOf(sel.X), s.Index())
		case types.MethodVal:
			e.errorf(sel.Pos(), "method values are not supported")
			return "/* method value */"
		case types.MethodExpr:
			e.errorf(sel.Pos(), "method expressions are not supported")
			return "/* method expression */"
		}
	}
	// package-qualified name
	if obj := e.info.Uses[sel.Sel]; obj != nil {
		if b, ok := obj.(*types.Builtin); ok {
			return b.Name()
		}
		if c, ok := obj.(*types.Const); ok {
			return e.constantExpr(c.Val(), c.Type())
		}
		if v, ok := obj.(*types.Var); ok && isOsStream(v) {
			return osStreamName(v)
		}
		if name, ok := e.names[obj]; ok {
			return name
		}
		return cppIdent(obj.Name())
	}
	return e.expr(sel.X) + "." + cppIdent(sel.Sel.Name)
}

// fieldPath walks an embedded field index path, e.g. d.Base.X.
func (e *emitter) fieldPath(recv string, recvType types.Type, index []int) string {
	cur := recvType
	curExpr := recv
	for _, idx := range index {
		for {
			if p, ok := cur.Underlying().(*types.Pointer); ok {
				cur = p.Elem()
				curExpr = "(*" + curExpr + ")"
				continue
			}
			break
		}
		st, ok := cur.Underlying().(*types.Struct)
		if !ok || idx >= st.NumFields() {
			return curExpr + "/* bad field path */"
		}
		curExpr = curExpr + "." + fieldCppName(st, idx)
		cur = st.Field(idx).Type()
	}
	return curExpr
}

// fieldCppName returns the C++ member name of struct field i. It must match
// the names used by emitStructDef.
func fieldCppName(st *types.Struct, i int) string {
	f := st.Field(i)
	name := cppIdent(f.Name())
	if name == "_" {
		name = fmt.Sprintf("_blank%d", i)
	}
	seen := map[string]bool{}
	for j := 0; j <= i; j++ {
		n := cppIdent(st.Field(j).Name())
		if n == "_" {
			n = fmt.Sprintf("_blank%d", j)
		}
		for seen[n] {
			n += "_"
		}
		seen[n] = true
		if j == i {
			name = n
		}
	}
	return name
}

// exprIndex renders x[i] for maps, strings, slices and arrays.
func (e *emitter) exprIndex(x *ast.IndexExpr) string {
	t := e.typeOf(x.X)
	if t == nil {
		return e.expr(x.X) + "[" + e.expr(x.Index) + "]"
	}
	switch u := t.Underlying().(type) {
	case *types.Map:
		return fmt.Sprintf("go_map_at(%s, %s)", e.expr(x.X), e.coerce(x.Index, u.Key()))
	case *types.Basic:
		if u.Kind() == types.String {
			return fmt.Sprintf("(static_cast<std::uint8_t>((%s)[%s]))", e.expr(x.X), e.expr(x.Index))
		}
	}
	return fmt.Sprintf("(%s)[%s]", e.expr(x.X), e.expr(x.Index))
}

// lvalue renders an expression usable on the left side of an assignment.
func (e *emitter) lvalue(x ast.Expr) string {
	if idx, ok := x.(*ast.IndexExpr); ok {
		if _, isMap := e.typeOf(idx.X).Underlying().(*types.Map); isMap {
			return fmt.Sprintf("(%s)[%s]", e.expr(idx.X), e.expr(idx.Index))
		}
	}
	return e.expr(x)
}

// exprSlice renders s[lo:hi] and s[lo:hi:max].
func (e *emitter) exprSlice(x *ast.SliceExpr) string {
	base := e.expr(x.X)
	lo := "0"
	if x.Low != nil {
		lo = e.expr(x.Low)
	}
	hi := "-1"
	if x.High != nil {
		hi = e.expr(x.High)
	}
	t := e.typeOf(x.X)
	switch u := t.Underlying().(type) {
	case *types.Basic:
		if u.Kind() == types.String {
			return fmt.Sprintf("go_str_slice(%s, %s, %s)", base, lo, hi)
		}
		e.errorf(x.Pos(), "cannot slice %s", t)
		return base
	case *types.Slice:
		if x.Slice3 {
			max := "0"
			if x.Max != nil {
				max = e.expr(x.Max)
			}
			return fmt.Sprintf("go_slice_expr3(%s, %s, %s, %s)", base, lo, hi, max)
		}
		return fmt.Sprintf("go_slice_expr(%s, %s, %s)", base, lo, hi)
	case *types.Array:
		return fmt.Sprintf("go_array_slice(%s, %s, %s)", base, lo, hi)
	default:
		e.errorf(x.Pos(), "cannot slice %s", t)
		return base
	}
}

// exprUnary renders unary expressions, including address-of with escape
// handling.
func (e *emitter) exprUnary(x *ast.UnaryExpr) string {
	switch x.Op {
	case token.AND:
		if id, ok := x.X.(*ast.Ident); ok {
			if obj := e.info.Uses[id]; obj != nil && e.heapVars[obj] {
				return e.names[obj]
			}
		}
		if lit, ok := x.X.(*ast.CompositeLit); ok {
			t := e.typeOf(lit)
			return fmt.Sprintf("gc_new<%s>(%s)", e.cppType(t), e.exprComposite(lit))
		}
		return "&(" + e.expr(x.X) + ")"
	case token.MUL:
		return "(*" + e.expr(x.X) + ")"
	case token.NOT:
		return "!(" + e.expr(x.X) + ")"
	case token.SUB:
		return "-(" + e.expr(x.X) + ")"
	case token.ADD:
		return "+(" + e.expr(x.X) + ")"
	case token.XOR:
		return "~(" + e.expr(x.X) + ")"
	case token.ARROW:
		e.errorf(x.Pos(), "channel receives are not supported")
		return "0"
	default:
		e.errorf(x.Pos(), "unsupported unary operator %s", x.Op)
		return e.expr(x.X)
	}
}

// isNilExpr reports whether x is the predeclared nil.
func (e *emitter) isNilExpr(x ast.Expr) bool {
	id, ok := x.(*ast.Ident)
	if !ok {
		return false
	}
	_, isNil := e.info.Uses[id].(*types.Nil)
	return isNil
}

// nilCheck renders x == nil (or != nil when negate is set).
func (e *emitter) nilCheck(x ast.Expr, negate bool) string {
	t := e.typeOf(x)
	v := e.expr(x)
	cmp := "=="
	if negate {
		cmp = "!="
	}
	if t == nil {
		return fmt.Sprintf("(%s %s nullptr)", v, cmp)
	}
	switch t.Underlying().(type) {
	case *types.Pointer, *types.Signature:
		return fmt.Sprintf("(%s %s nullptr)", v, cmp)
	case *types.Slice:
		return fmt.Sprintf("(%s.data %s nullptr)", v, cmp)
	case *types.Map:
		if negate {
			return fmt.Sprintf("(!%s.empty())", v)
		}
		return fmt.Sprintf("(%s.empty())", v)
	case *types.Interface:
		return fmt.Sprintf("(%s.tab %s nullptr)", v, cmp)
	case *types.Chan:
		e.errorf(x.Pos(), "channels are not supported")
		return "false"
	default:
		return fmt.Sprintf("(%s %s nullptr)", v, cmp)
	}
}

// exprBinary renders binary expressions.
func (e *emitter) exprBinary(x *ast.BinaryExpr) string {
	if x.Op == token.EQL || x.Op == token.NEQ {
		negate := x.Op == token.NEQ
		if e.isNilExpr(x.Y) {
			return e.nilCheck(x.X, negate)
		}
		if e.isNilExpr(x.X) {
			return e.nilCheck(x.Y, negate)
		}
	}
	l := e.expr(x.X)
	r := e.expr(x.Y)
	if x.Op == token.AND_NOT {
		return "(" + l + " & ~(" + r + "))"
	}
	return "(" + l + " " + x.Op.String() + " " + r + ")"
}

// exprTypeAssert renders x.(T).
func (e *emitter) exprTypeAssert(x *ast.TypeAssertExpr) string {
	if x.Type == nil {
		e.errorf(x.Pos(), "type switches are not supported")
		return "0"
	}
	target := e.typeOf(x.Type)
	if isInterface(target) {
		e.errorf(x.Pos(), "interface-to-interface assertions are not supported")
		return "0"
	}
	return fmt.Sprintf("go_assert<%s>(%s)", e.cppType(target), e.expr(x.X))
}

// closureContext saves and restores the per-function emission state.
type closureContext struct {
	fn        *funcContext
	localUsed map[string]int
}

func (e *emitter) pushClosure(sig *types.Signature) *closureContext {
	ctx := &closureContext{fn: e.fn, localUsed: e.localUsed}
	e.fn = &funcContext{sig: sig}
	e.localUsed = map[string]int{}
	return ctx
}

func (e *emitter) popClosure(ctx *closureContext) {
	e.fn = ctx.fn
	e.localUsed = ctx.localUsed
}

// exprFuncLit renders a Go func literal as a C++ lambda capturing by
// reference (Go closures capture variables, and defers run in scope).
func (e *emitter) exprFuncLit(lit *ast.FuncLit) string {
	sig := e.typeOf(lit).Underlying().(*types.Signature)
	var paramsStr string
	body := e.capture(func() {
		ctx := e.pushClosure(sig)
		defer e.popClosure(ctx)
		paramsStr = e.funcParamList(lit.Type, nil, sig)
		for _, setup := range e.fn.setup {
			e.line(setup)
		}
		if blockHasDefer(lit.Body) {
			e.line("go_defer_chain _defer;")
		}
		e.emitBlockContents(lit.Body)
	})
	ret := e.cppType(sig.Results())
	return fmt.Sprintf("[&](%s) -> %s {\n%s}", paramsStr, ret, body)
}

// fieldNames flattens the names of a field list.
func fieldNames(fl *ast.FieldList) []string {
	var names []string
	if fl == nil {
		return names
	}
	for _, f := range fl.List {
		if len(f.Names) == 0 {
			names = append(names, "")
			continue
		}
		for _, n := range f.Names {
			names = append(names, n.Name)
		}
	}
	return names
}

// exprCall renders calls: builtins, conversions, methods and functions.
func (e *emitter) exprCall(call *ast.CallExpr) string {
	// builtin?
	if id, ok := call.Fun.(*ast.Ident); ok {
		if b, ok := e.info.Uses[id].(*types.Builtin); ok {
			return e.builtinCall(b.Name(), call)
		}
	}
	// type conversion?
	if tv, ok := e.info.Types[call.Fun]; ok && tv.IsType() {
		return e.conversion(tv.Type, call.Args)
	}
	// method call?
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		if s := e.info.Selections[sel]; s != nil && s.Kind() == types.MethodVal {
			return e.methodCall(sel, call)
		}
	}
	// standard library function?
	if mapped, handled := e.stdlibCall(call); handled {
		return mapped
	}
	// plain function or function value
	callee := e.expr(call.Fun)
	obj := e.calleeObject(call.Fun)
	sig, _ := e.typeOf(call.Fun).Underlying().(*types.Signature)
	return e.callWith(callee, sig, call, obj)
}

// calleeObject returns the go/types object for a callee, if it is a function.
func (e *emitter) calleeObject(fun ast.Expr) *types.Func {
	var id *ast.Ident
	switch f := fun.(type) {
	case *ast.Ident:
		id = f
	case *ast.SelectorExpr:
		id = f.Sel
	}
	if id == nil {
		return nil
	}
	fn, _ := e.info.Uses[id].(*types.Func)
	return fn
}

// stdlibCall maps supported standard library calls to runtime shims.
func (e *emitter) stdlibCall(call *ast.CallExpr) (string, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	pkgIdent, ok := sel.X.(*ast.Ident)
	if !ok {
		return "", false
	}
	pn, ok := e.info.Uses[pkgIdent].(*types.PkgName)
	if !ok {
		return "", false
	}
	key := pn.Imported().Name() + "." + sel.Sel.Name
	mapped, ok := stdlibCalls[key]
	if !ok {
		return "", false
	}
	var args []string
	for _, a := range call.Args {
		args = append(args, e.expr(a))
	}
	switch key {
	case "strconv.ParseFloat":
		// ignore the bitSize argument: our shim always returns float64
		return fmt.Sprintf("%s(%s)", mapped, args[0]), true
	case "strings.ReplaceAll":
		return fmt.Sprintf("go_strings_replace(%s, %s, %s, -1)", args[0], args[1], args[2]), true
	case "os.Exit":
		return fmt.Sprintf("go_exit(static_cast<std::int64_t>(%s))", args[0]), true
	case "time.Sleep":
		return fmt.Sprintf("go_time_sleep(static_cast<std::int64_t>(%s))", args[0]), true
	}
	return mapped + "(" + strings.Join(args, ", ") + ")", true
}

// callWith renders a call with variadic packing and argument coercion.
func (e *emitter) callWith(callee string, sig *types.Signature, call *ast.CallExpr, obj *types.Func) string {
	if sig == nil {
		var args []string
		for _, a := range call.Args {
			args = append(args, e.expr(a))
		}
		return callee + "(" + strings.Join(args, ", ") + ")"
	}
	// multi-value expansion: g(f()) where f returns several values
	if len(call.Args) == 1 && e.isTupleExpr(call.Args[0]) && sig.Params().Len() > 1 && !sig.Variadic() {
		t := e.tmpName()
		var gets []string
		for i := 0; i < sig.Params().Len(); i++ {
			gets = append(gets, fmt.Sprintf("std::get<%d>(%s)", i, t))
		}
		return fmt.Sprintf("([&]() { auto %s = %s; return %s(%s); }())",
			t, e.expr(call.Args[0]), callee, strings.Join(gets, ", "))
	}

	isExtern := obj != nil && e.externs[obj]
	nparams := sig.Params().Len()
	fixed := nparams
	if sig.Variadic() {
		fixed--
	}
	var args []string
	for i := 0; i < fixed && i < len(call.Args); i++ {
		p := sig.Params().At(i)
		arg := e.coerce(call.Args[i], p.Type())
		if isExtern && isStringType(p.Type()) {
			// C sees a NUL terminated buffer; the temporary keeps it alive
			// for the duration of the call.
			arg = "std::string(" + arg + ").c_str()"
		}
		args = append(args, arg)
	}
	if sig.Variadic() {
		elem := sig.Params().At(nparams - 1).Type().(*types.Slice).Elem()
		if call.Ellipsis.IsValid() && len(call.Args) > 0 {
			// f(xs...)
			args = append(args, e.expr(call.Args[len(call.Args)-1]))
		} else {
			var packed []string
			for i := fixed; i < len(call.Args); i++ {
				packed = append(packed, e.coerce(call.Args[i], elem))
			}
			args = append(args, e.cppType(elem)+"{"+strings.Join(packed, ", ")+"}")
		}
	}
	return callee + "(" + strings.Join(args, ", ") + ")"
}

// methodCall renders a method invocation.
func (e *emitter) methodCall(sel *ast.SelectorExpr, call *ast.CallExpr) string {
	s := e.info.Selections[sel]
	obj := s.Obj().(*types.Func)
	sig := obj.Type().(*types.Signature)
	recv := e.expr(sel.X)

	// coerce arguments to the method parameter types
	nparams := sig.Params().Len()
	fixed := nparams
	if sig.Variadic() {
		fixed--
	}
	var args []string
	for i := 0; i < fixed && i < len(call.Args); i++ {
		args = append(args, e.coerce(call.Args[i], sig.Params().At(i).Type()))
	}
	if sig.Variadic() {
		elem := sig.Params().At(nparams - 1).Type().(*types.Slice).Elem()
		if call.Ellipsis.IsValid() && len(call.Args) > 0 {
			args = append(args, e.expr(call.Args[len(call.Args)-1]))
		} else {
			var packed []string
			for i := fixed; i < len(call.Args); i++ {
				packed = append(packed, e.coerce(call.Args[i], elem))
			}
			args = append(args, e.cppType(elem)+"{"+strings.Join(packed, ", ")+"}")
		}
	}
	return e.methodCallString(sel, recv, args)
}

// methodCallString builds the C++ call for a method selection where the
// receiver and arguments are already rendered.
func (e *emitter) methodCallString(sel *ast.SelectorExpr, recv string, args []string) string {
	s := e.info.Selections[sel]
	if s == nil {
		return recv + "." + cppIdent(sel.Sel.Name) + "(" + strings.Join(args, ", ") + ")"
	}
	obj := s.Obj().(*types.Func)
	sig := obj.Type().(*types.Signature)
	recvType := sig.Recv().Type()

	argStr := strings.Join(args, ", ")
	if isInterface(recvType) {
		info := e.ifaceInfoFor(recvType)
		idx := e.methodIndex(info, obj)
		extra := ""
		if argStr != "" {
			extra = ", " + argStr
		}
		return fmt.Sprintf("%s.tab->m%d(%s.data%s)", recv, idx, recv, extra)
	}

	recvArg := recv
	if _, recvIsPtr := recvType.Underlying().(*types.Pointer); recvIsPtr {
		if _, exprIsPtr := e.typeOf(sel.X).Underlying().(*types.Pointer); !exprIsPtr {
			recvArg = "(&" + recv + ")"
		}
	}
	all := append([]string{recvArg}, args...)
	return e.names[obj] + "(" + strings.Join(all, ", ") + ")"
}

// methodIndex finds the index of a method in an interface's generated itab.
func (e *emitter) methodIndex(info *ifaceInfo, obj *types.Func) int {
	for i, m := range info.methods {
		if m.Name() == obj.Name() {
			return i
		}
	}
	return 0
}

// builtinCall renders calls to Go builtins.
func (e *emitter) builtinCall(name string, call *ast.CallExpr) string {
	args := call.Args
	switch name {
	case "len":
		return e.lenExpr(args[0])
	case "cap":
		return e.capExpr(args[0])
	case "append":
		return e.appendExpr(call)
	case "copy":
		return fmt.Sprintf("go_copy(%s, %s)", e.expr(args[0]), e.expr(args[1]))
	case "make":
		return e.makeExpr(call)
	case "new":
		t := e.typeOf(args[0])
		return fmt.Sprintf("gc_new<%s>()", e.cppType(t))
	case "delete":
		return fmt.Sprintf("(%s).erase(%s)", e.expr(args[0]), e.expr(args[1]))
	case "panic":
		return fmt.Sprintf("go_panic_str(go_format(%s))", e.expr(args[0]))
	case "recover":
		return "go_recover()"
	case "print":
		var parts []string
		for _, a := range args {
			parts = append(parts, e.expr(a))
		}
		return "go_eprint(" + strings.Join(parts, ", ") + ")"
	case "println":
		var parts []string
		for _, a := range args {
			parts = append(parts, e.expr(a))
		}
		return "go_eprintln(" + strings.Join(parts, ", ") + ")"
	case "close":
		e.errorf(call.Pos(), "channels are not supported")
		return "0"
	case "complex", "real", "imag":
		e.errorf(call.Pos(), "complex numbers are not supported")
		return "0"
	default:
		e.errorf(call.Pos(), "unsupported builtin %s", name)
		return "0"
	}
}

// lenExpr renders len(x).
func (e *emitter) lenExpr(x ast.Expr) string {
	t := e.typeOf(x)
	v := e.expr(x)
	switch u := t.Underlying().(type) {
	case *types.Basic:
		if u.Kind() == types.String {
			return fmt.Sprintf("(static_cast<std::int64_t>((%s).size()))", v)
		}
	case *types.Array:
		return strconv.FormatInt(u.Len(), 10)
	case *types.Slice:
		return fmt.Sprintf("(static_cast<std::int64_t>((%s).size()))", v)
	case *types.Map:
		return fmt.Sprintf("(static_cast<std::int64_t>((%s).size()))", v)
	}
	e.errorf(x.Pos(), "unsupported len argument %s", t)
	return "0"
}

// capExpr renders cap(x).
func (e *emitter) capExpr(x ast.Expr) string {
	t := e.typeOf(x)
	v := e.expr(x)
	switch u := t.Underlying().(type) {
	case *types.Array:
		return strconv.FormatInt(u.Len(), 10)
	case *types.Slice:
		return fmt.Sprintf("(static_cast<std::int64_t>((%s).capacity()))", v)
	}
	e.errorf(x.Pos(), "unsupported cap argument %s", t)
	return "0"
}

// appendExpr renders append(x, ...) and append(x, y...).
func (e *emitter) appendExpr(call *ast.CallExpr) string {
	first := e.expr(call.Args[0])
	var rest []string
	for _, a := range call.Args[1:] {
		rest = append(rest, e.expr(a))
	}
	if call.Ellipsis.IsValid() && len(rest) == 1 {
		return fmt.Sprintf("go_append_spread(%s, %s)", first, rest[0])
	}
	return fmt.Sprintf("go_append(%s, %s)", first, strings.Join(rest, ", "))
}

// makeExpr renders make(...).
func (e *emitter) makeExpr(call *ast.CallExpr) string {
	t := e.typeOf(call.Args[0])
	switch u := t.Underlying().(type) {
	case *types.Slice:
		if len(call.Args) >= 3 {
			return fmt.Sprintf("go_slice<%s>::make(%s, %s)", e.cppType(u.Elem()), e.expr(call.Args[1]), e.expr(call.Args[2]))
		}
		return fmt.Sprintf("go_slice<%s>::make(%s)", e.cppType(u.Elem()), e.expr(call.Args[1]))
	case *types.Map:
		return e.cppType(t) + "{}"
	case *types.Chan:
		e.errorf(call.Pos(), "channels are not supported")
		return "0"
	}
	e.errorf(call.Pos(), "unsupported make type %s", t)
	return "0"
}

// conversion renders a Go type conversion T(x).
func (e *emitter) conversion(target types.Type, args []ast.Expr) string {
	if len(args) != 1 {
		e.errorf(token.NoPos, "conversions with %d arguments are not supported", len(args))
		return "0"
	}
	src := e.expr(args[0])
	st := e.typeOf(args[0])

	if isInterface(target) {
		if st != nil && isInterface(st) {
			return src
		}
		return e.ifaceConvert(src, st, target)
	}
	// string(...)
	if basic, ok := target.Underlying().(*types.Basic); ok && basic.Kind() == types.String {
		if stBasic, ok := st.Underlying().(*types.Basic); ok && stBasic.Info()&types.IsInteger != 0 {
			return "go_int_to_string(" + src + ")"
		}
		if sl, ok := st.Underlying().(*types.Slice); ok {
			if eb, ok := sl.Elem().Underlying().(*types.Basic); ok {
				if eb.Kind() == types.Uint8 {
					return "go_bytes_to_string(" + src + ")"
				}
				if eb.Kind() == types.Int32 {
					return "go_runes_to_string(" + src + ")"
				}
			}
		}
		return src
	}
	// []byte(s) / []rune(s)
	if sl, ok := target.Underlying().(*types.Slice); ok {
		if eb, ok := sl.Elem().Underlying().(*types.Basic); ok {
			if stBasic, ok := st.Underlying().(*types.Basic); ok && stBasic.Kind() == types.String {
				if eb.Kind() == types.Uint8 {
					return "go_string_to_bytes(" + src + ")"
				}
				if eb.Kind() == types.Int32 {
					return "go_string_to_runes(" + src + ")"
				}
			}
		}
	}
	// struct to struct conversion with identical underlying fields
	if _, ok := target.Underlying().(*types.Struct); ok {
		if _, ok := st.Underlying().(*types.Struct); ok && e.cppType(target) != e.cppType(st) {
			return e.structConvert(target, src)
		}
	}
	return fmt.Sprintf("static_cast<%s>(%s)", e.cppType(target), src)
}

// structConvert copies fields between distinct C++ struct types.
func (e *emitter) structConvert(target types.Type, src string) string {
	st := target.Underlying().(*types.Struct)
	var fields []string
	for i := 0; i < st.NumFields(); i++ {
		fields = append(fields, fmt.Sprintf("%s.%s", src, fieldCppName(st, i)))
	}
	return e.cppType(target) + "{" + strings.Join(fields, ", ") + "}"
}

// isStringType reports whether t is a Go string type.
func isStringType(t types.Type) bool {
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Kind() == types.String
}

// ifaceConvert converts a concrete value to an interface value.
func (e *emitter) ifaceConvert(src string, srcType, target types.Type) string {
	info := e.ifaceInfoFor(target)
	if info == nil {
		return src
	}
	if srcType == nil {
		return info.cppName + "{}"
	}
	if isInterface(srcType) {
		// identical interface types only
		return src
	}
	key := itabKey{concrete: srcType, iface: target}
	e.requestItab(key)
	return fmt.Sprintf("go_make_iface<%s>(%s, &%s)", info.cppName, src, e.itabInstanceName(key))
}

// requestItab registers that an interface table instance is needed.
func (e *emitter) requestItab(key itabKey) {
	if !e.itabs[key] {
		e.itabs[key] = true
		e.itabOrder = append(e.itabOrder, key)
	}
}

// itabInstanceName returns the C++ name of a generated interface table.
func (e *emitter) itabInstanceName(key itabKey) string {
	info := e.ifaceInfoFor(key.iface)
	if info != nil && info.isEmpty {
		return "_itab_" + e.typeMangle(key.concrete) + "_empty"
	}
	return "_itab_" + e.typeMangle(key.concrete) + "_" + e.typeMangle(key.iface)
}

// coerce renders x and applies any representation change needed to treat it
// as target (interface boxing, zero values for nil).
func (e *emitter) coerce(x ast.Expr, target types.Type) string {
	old := e.want
	e.want = target
	src := e.expr(x)
	e.want = old
	if target == nil {
		return src
	}
	if e.isNilExpr(x) {
		return e.nilValue(target)
	}
	st := e.typeOf(x)
	if st == nil {
		return src
	}
	if isInterface(target) && !isInterface(st) {
		return e.ifaceConvert(src, st, target)
	}
	return src
}

// nilValue renders the nil value of a type.
func (e *emitter) nilValue(t types.Type) string {
	if t == nil {
		return "nullptr"
	}
	switch t.Underlying().(type) {
	case *types.Pointer, *types.Signature:
		return "nullptr"
	case *types.Slice, *types.Map, *types.Interface:
		return e.cppType(t) + "{}"
	case *types.Chan:
		return "nullptr"
	default:
		return "nullptr"
	}
}

// zeroValue renders the Go zero value of a type.
func (e *emitter) zeroValue(t types.Type) string {
	if t == nil {
		return "nullptr"
	}
	switch u := t.Underlying().(type) {
	case *types.Basic:
		switch {
		case u.Info()&types.IsBoolean != 0:
			return "false"
		case u.Info()&types.IsString != 0:
			return "std::string()"
		case u.Info()&types.IsNumeric != 0:
			return "0"
		default:
			return "0"
		}
	case *types.Pointer, *types.Slice, *types.Map, *types.Signature, *types.Chan, *types.Interface:
		return e.nilValue(t)
	default:
		return e.cppType(t) + "{}"
	}
}
