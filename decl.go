package main

// Declaration emission: functions and methods, interface table instances and
// extern "C" wrappers for exported Go functions.

import (
	"fmt"
	"go/ast"
	"go/types"
	"strconv"
	"strings"
)

// emitFuncSignature emits a function prototype.
func (e *emitter) emitFuncSignature(fd *ast.FuncDecl, proto bool) {
	obj, _ := e.info.Defs[fd.Name].(*types.Func)
	if obj == nil {
		return
	}
	sig := obj.Type().(*types.Signature)
	var params []string
	if sig.Recv() != nil {
		params = append(params, e.cppType(sig.Recv().Type())+" _recv")
	}
	for i := 0; i < sig.Params().Len(); i++ {
		p := sig.Params().At(i)
		name := p.Name()
		if name == "" || name == "_" {
			name = fmt.Sprintf("_a%d", i)
		}
		params = append(params, e.cppType(p.Type())+" "+cppIdent(name))
	}
	e.line("auto %s(%s) -> %s;", e.names[obj], strings.Join(params, ", "), e.cppType(sig.Results()))
}

// emitFunc emits a complete function or method definition.
func (e *emitter) emitFunc(fd *ast.FuncDecl) {
	obj, _ := e.info.Defs[fd.Name].(*types.Func)
	if obj == nil {
		return
	}
	sig := obj.Type().(*types.Signature)
	e.beginLocals()
	e.fn = &funcContext{sig: sig}
	e.fn.hasDefer = blockHasDefer(fd.Body)

	var recv *ast.FieldList
	if fd.Recv != nil {
		recv = fd.Recv
	}
	paramsStr := e.funcParamList(fd.Type, recv, sig)

	e.line("auto %s(%s) -> %s", e.names[obj], paramsStr, e.cppType(sig.Results()))
	e.line("{")
	e.indent++
	for _, setup := range e.fn.setup {
		e.line(setup)
	}

	useTry := e.fn.hasDefer
	if useTry {
		e.line("go_defer_chain _defer;")
		e.line("try {")
		e.indent++
	}
	e.emitBlockContents(fd.Body)
	if useTry {
		e.indent--
		e.line("} catch (go_panic& _p) {")
		e.indent++
		e.line("go_panic_ctx _ctx;")
		e.line("_ctx.value = _p.value;")
		e.line("go_panic_ctx* _prev = go_panic_current;")
		e.line("go_panic_current = &_ctx;")
		e.line("try { _defer.run(); } catch (...) { go_panic_current = _prev; throw; }")
		e.line("go_panic_current = _prev;")
		e.line("if (!_ctx.recovered) throw;")
		if sig.Results().Len() > 0 {
			e.line("return %s;", e.zeroValue(sig.Results()))
		} else {
			e.line("return;")
		}
		e.indent--
		e.line("}")
	}
	e.indent--
	e.line("}")
	e.line("")
	e.endLocals()
	e.fn = nil
}

// funcParamList declares the receiver, parameters and named results of a
// function, returning the C++ parameter list. Declarations that must appear
// inside the body (named results, heap copies of address-taken parameters)
// are queued in e.fn.setup.
func (e *emitter) funcParamList(ft *ast.FuncType, recv *ast.FieldList, sig *types.Signature) string {
	var params []string
	if recv != nil && sig.Recv() != nil {
		name := "_recv"
		if len(recv.List) > 0 && len(recv.List[0].Names) > 0 {
			name = recv.List[0].Names[0].Name
		}
		obj := sig.Recv()
		unique := e.uniqueLocal(name)
		e.names[obj] = unique
		params = append(params, e.cppType(obj.Type())+" "+unique)
	}
	names := fieldNames(ft.Params)
	for i := 0; i < sig.Params().Len(); i++ {
		p := sig.Params().At(i)
		name := ""
		if i < len(names) {
			name = names[i]
		}
		if name == "" || name == "_" {
			name = fmt.Sprintf("_a%d", i)
		}
		unique := e.uniqueLocal(name)
		e.names[p] = unique
		if e.heapVars[p] {
			heapName := e.uniqueLocal(unique + "_h")
			e.names[p] = heapName
			e.fn.setup = append(e.fn.setup,
				fmt.Sprintf("%s* %s = gc_new<%s>(%s);", e.cppType(p.Type()), heapName, e.cppType(p.Type()), unique))
		}
		params = append(params, e.cppType(p.Type())+" "+unique)
	}
	// named results
	e.fn.results = make([]types.Object, sig.Results().Len())
	if ft.Results != nil {
		resNames := fieldNames(ft.Results)
		for i := 0; i < sig.Results().Len() && i < len(resNames); i++ {
			if resNames[i] == "" || resNames[i] == "_" {
				continue
			}
			obj := sig.Results().At(i)
			unique := e.uniqueLocal(resNames[i])
			e.names[obj] = unique
			e.fn.results[i] = obj
			e.fn.setup = append(e.fn.setup, fmt.Sprintf("%s %s{};", e.cppType(obj.Type()), unique))
		}
	}
	return strings.Join(params, ", ")
}

// itabSuffix is the name fragment identifying an interface in itab names.
func (e *emitter) itabSuffix(info *ifaceInfo, key itabKey) string {
	if info.isEmpty {
		return "empty"
	}
	return e.typeMangle(key.iface)
}

// emitItabs emits interface table instances and their thunks.
func (e *emitter) emitItabs() {
	for _, key := range e.itabOrder {
		e.emitItab(key)
	}
}

// emitItab emits one interface table instance for (concrete, iface).
func (e *emitter) emitItab(key itabKey) {
	info := e.ifaceInfoFor(key.iface)
	if info == nil {
		return
	}
	c := key.concrete
	suffix := e.typeMangle(c) + "_" + e.itabSuffix(info, key)

	strThunk := "_strthunk_" + suffix
	if _, isPtr := c.Underlying().(*types.Pointer); isPtr {
		e.line("static std::string %s(void* _d) { return go_format(static_cast<%s>(_d)); }", strThunk, e.cppType(c))
	} else {
		e.line("static std::string %s(void* _d) { return go_format(*static_cast<%s*>(_d)); }", strThunk, e.cppType(c))
	}

	var methodThunks []string
	for i, m := range info.methods {
		thunk := fmt.Sprintf("_thunk_%s_%d", suffix, i)
		methodThunks = append(methodThunks, thunk)
		e.emitMethodThunk(thunk, c, m)
	}

	fields := []string{
		strconv.Quote(types.TypeString(c, func(p *types.Package) string {
			if p == nil {
				return ""
			}
			return p.Name()
		})),
		fmt.Sprintf("go_type_id<%s>()", e.cppType(c)),
		strThunk,
	}
	fields = append(fields, methodThunks...)
	e.line("static const %s %s = { %s };", info.itabName, e.itabInstanceName(key), strings.Join(fields, ", "))
	e.line("")
}

// emitMethodThunk emits the adapter that calls a concrete method through the
// void* data pointer of an interface value.
func (e *emitter) emitMethodThunk(name string, c types.Type, m *types.Func) {
	msig := m.Type().(*types.Signature)
	params := []string{"void* _d"}
	for i := 0; i < msig.Params().Len(); i++ {
		p := msig.Params().At(i)
		params = append(params, fmt.Sprintf("%s _a%d", e.cppType(p.Type()), i))
	}
	e.line("static %s %s(%s)", e.cppType(msig.Results()), name, strings.Join(params, ", "))
	e.line("{")
	e.indent++

	base := c
	if ptr, ok := c.Underlying().(*types.Pointer); ok {
		base = ptr.Elem()
	}
	e.line("%s* _r = static_cast<%s*>(_d);", e.cppType(base), e.cppType(base))

	obj, _, _ := types.LookupFieldOrMethod(c, false, m.Pkg(), m.Name())
	fn, _ := obj.(*types.Func)
	call := "/* missing method */"
	if fn != nil {
		var callArgs []string
		fsig := fn.Type().(*types.Signature)
		recvArg := "*_r"
		if _, isPtr := fsig.Recv().Type().(*types.Pointer); isPtr {
			recvArg = "_r"
		}
		callArgs = append(callArgs, recvArg)
		for i := 0; i < msig.Params().Len(); i++ {
			callArgs = append(callArgs, fmt.Sprintf("_a%d", i))
		}
		call = fmt.Sprintf("%s(%s)", e.names[fn], strings.Join(callArgs, ", "))
	}
	if msig.Results().Len() == 0 {
		e.line("%s;", call)
	} else {
		e.line("return %s;", call)
	}
	e.indent--
	e.line("}")
}

// isCCompatible reports whether a Go type can cross an extern "C" boundary.
func isCCompatible(t types.Type) bool {
	switch u := t.Underlying().(type) {
	case *types.Basic:
		switch u.Kind() {
		case types.Bool, types.Int, types.Int8, types.Int16, types.Int32, types.Int64,
			types.Uint, types.Uint8, types.Uint16, types.Uint32, types.Uint64,
			types.Uintptr, types.Float32, types.Float64:
			return true
		}
		return false
	case *types.Pointer:
		return true
	}
	return false
}

// emitExports emits extern "C" wrappers for //go:export functions.
func (e *emitter) emitExports() {
	for _, u := range e.units {
		e.unit = u
		e.info = u.info
		for _, f := range u.files {
			for _, decl := range f.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Body == nil || fd.Recv != nil {
					continue
				}
				obj, _ := u.info.Defs[fd.Name].(*types.Func)
				if obj == nil || !e.exports[obj] {
					continue
				}
				e.emitExportWrapper(fd, obj)
			}
		}
	}
}

// emitExportWrapper emits one extern "C" wrapper around a Go function.
func (e *emitter) emitExportWrapper(fd *ast.FuncDecl, obj *types.Func) {
	sig := obj.Type().(*types.Signature)
	if sig.Results().Len() > 1 {
		e.errorf(fd.Pos(), "cannot export %s: multiple return values are not C-compatible", obj.Name())
		return
	}
	var params []string
	var args []string
	for i := 0; i < sig.Params().Len(); i++ {
		p := sig.Params().At(i)
		if !isCCompatible(p.Type()) {
			e.errorf(fd.Pos(), "cannot export %s: parameter type %s is not C-compatible", obj.Name(), p.Type())
			return
		}
		name := fmt.Sprintf("_c%d", i)
		params = append(params, e.externType(p.Type())+" "+name)
		args = append(args, name)
	}
	ret := "void"
	if sig.Results().Len() == 1 {
		r := sig.Results().At(0).Type()
		if !isCCompatible(r) {
			e.errorf(fd.Pos(), "cannot export %s: return type %s is not C-compatible", obj.Name(), r)
			return
		}
		ret = e.externType(r)
	}
	call := fmt.Sprintf("%s(%s)", e.names[obj], strings.Join(args, ", "))
	if sig.Results().Len() == 1 {
		e.line("extern \"C\" %s %s(%s) { return %s; }", ret, obj.Name(), strings.Join(params, ", "), call)
	} else {
		e.line("extern \"C\" %s %s(%s) { %s; }", ret, obj.Name(), strings.Join(params, ", "), call)
	}
}
