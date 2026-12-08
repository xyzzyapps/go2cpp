package main

// Statement emission: Go statements are lowered to C++ statements. Control
// flow uses explicit labels for Go's labeled break/continue, switch clauses
// are lowered to a goto chain (Go case expressions are not C++ constants),
// and defer statements push closures onto a function-scoped defer chain.

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"strings"
)

// tmpName returns a fresh temporary identifier.
func (e *emitter) tmpName() string {
	e.tmpCount++
	return fmt.Sprintf("_t%d", e.tmpCount)
}

// labelName returns a fresh label identifier.
func (e *emitter) labelName() string {
	e.labelCount++
	return fmt.Sprintf("_l%d", e.labelCount)
}

// beginLocals resets the per-function local name bookkeeping.
func (e *emitter) beginLocals() {
	e.localUsed = map[string]int{}
	e.tmpCount = 0
}

// endLocals is a hook kept for symmetry with beginLocals.
func (e *emitter) endLocals() {}

// uniqueLocal returns a unique C++ name for a local Go identifier.
func (e *emitter) uniqueLocal(base string) string {
	base = cppIdent(base)
	if base == "" || base == "_" {
		base = "_blank"
	}
	if e.localUsed[base] == 0 {
		e.localUsed[base] = 1
		return base
	}
	for {
		e.localUsed[base]++
		candidate := fmt.Sprintf("%s_%d", base, e.localUsed[base])
		if e.localUsed[candidate] == 0 {
			e.localUsed[candidate] = 1
			return candidate
		}
	}
}

// localRef returns the C++ expression that refers to a local object.
func (e *emitter) localRef(obj types.Object) string {
	name := e.names[obj]
	if name == "" {
		name = cppIdent(obj.Name())
	}
	if e.heapVars[obj] {
		return "(*" + name + ")"
	}
	return name
}

// emitBlockContents emits the statements of a block without extra braces.
func (e *emitter) emitBlockContents(b *ast.BlockStmt) {
	if b == nil {
		return
	}
	for _, s := range b.List {
		e.emitStmt(s)
	}
}

// emitStmt dispatches one Go statement.
func (e *emitter) emitStmt(s ast.Stmt) {
	if s == nil {
		return
	}
	switch s := s.(type) {
	case *ast.BlockStmt:
		e.line("{")
		e.indent++
		e.emitBlockContents(s)
		e.indent--
		e.line("}")
	case *ast.ExprStmt:
		e.line("%s;", e.expr(s.X))
	case *ast.AssignStmt:
		e.emitAssign(s)
	case *ast.IncDecStmt:
		e.line("%s%s;", e.lvalue(s.X), s.Tok.String())
	case *ast.ReturnStmt:
		e.emitReturn(s)
	case *ast.IfStmt:
		e.emitIf(s)
	case *ast.ForStmt:
		e.emitFor(s, "")
	case *ast.RangeStmt:
		e.emitRange(s, "")
	case *ast.SwitchStmt:
		e.emitSwitch(s, "")
	case *ast.TypeSwitchStmt:
		e.errorf(s.Pos(), "type switches are not supported")
	case *ast.BranchStmt:
		e.emitBranch(s)
	case *ast.LabeledStmt:
		e.emitLabeled(s)
	case *ast.DeferStmt:
		e.emitDefer(s)
	case *ast.DeclStmt:
		e.emitDeclStmt(s)
	case *ast.EmptyStmt:
		// nothing
	case *ast.GoStmt:
		e.errorf(s.Pos(), "goroutines (go statements) are not supported")
	case *ast.SendStmt:
		e.errorf(s.Pos(), "channel sends are not supported")
	case *ast.SelectStmt:
		e.errorf(s.Pos(), "select statements are not supported")
	default:
		e.errorf(s.Pos(), "unsupported statement %T", s)
	}
}

// emitAssign emits a Go assignment (plain, compound or :=).
func (e *emitter) emitAssign(s *ast.AssignStmt) {
	switch s.Tok {
	case token.DEFINE:
		e.emitDefine(s)
	case token.ASSIGN:
		e.emitPlainAssign(s)
	default:
		lhs := e.lvalue(s.Lhs[0])
		rhs := e.coerce(s.Rhs[0], e.typeOf(s.Lhs[0]))
		op := s.Tok.String()
		if op == "&^=" {
			e.line("%s = %s & ~(%s);", lhs, lhs, rhs)
			return
		}
		e.line("%s %s %s;", lhs, op, rhs)
	}
}

// isTupleExpr reports whether an expression yields multiple values.
func (e *emitter) isTupleExpr(x ast.Expr) bool {
	_, ok := e.typeOf(x).(*types.Tuple)
	return ok
}

// mapIndexParts returns the map and key expressions of m[k].
func (e *emitter) mapIndexParts(x ast.Expr) (ast.Expr, ast.Expr, bool) {
	idx, ok := x.(*ast.IndexExpr)
	if !ok {
		return nil, nil, false
	}
	if _, isMap := e.typeOf(idx.X).Underlying().(*types.Map); !isMap {
		return nil, nil, false
	}
	return idx.X, idx.Index, true
}

// emitPlainAssign emits lhs = rhs (single or multiple values).
func (e *emitter) emitPlainAssign(s *ast.AssignStmt) {
	// v, ok = m[k]
	if len(s.Lhs) == 2 && len(s.Rhs) == 1 {
		if m, k, ok := e.mapIndexParts(s.Rhs[0]); ok {
			t := e.tmpName()
			e.line("auto %s = go_map_get(%s, %s);", t, e.expr(m), e.expr(k))
			e.assignTo(s.Lhs[0], t+".first")
			e.assignTo(s.Lhs[1], t+".second")
			return
		}
		if ta, ok := s.Rhs[0].(*ast.TypeAssertExpr); ok {
			t := e.tmpName()
			target := e.assertTargetType(ta)
			e.line("auto %s = go_assert_ok<%s>(%s);", t, e.cppType(target), e.expr(ta.X))
			e.assignTo(s.Lhs[0], t+".first")
			e.assignTo(s.Lhs[1], t+".second")
			return
		}
	}
	// a, b = f()
	if len(s.Rhs) == 1 && e.isTupleExpr(s.Rhs[0]) {
		t := e.tmpName()
		e.line("auto %s = %s;", t, e.expr(s.Rhs[0]))
		for i, l := range s.Lhs {
			if isBlank(l) {
				continue
			}
			e.assignTo(l, fmt.Sprintf("std::get<%d>(%s)", i, t))
		}
		return
	}
	for i := range s.Lhs {
		if i >= len(s.Rhs) {
			break
		}
		if isBlank(s.Lhs[i]) {
			e.line("(void)(%s);", e.expr(s.Rhs[i]))
			continue
		}
		target := e.typeOf(s.Lhs[i])
		e.line("%s = %s;", e.lvalue(s.Lhs[i]), e.coerce(s.Rhs[i], target))
	}
}

// assignTo assigns an already rendered C++ expression to a Go lhs.
func (e *emitter) assignTo(lhs ast.Expr, value string) {
	if isBlank(lhs) {
		e.line("(void)(%s);", value)
		return
	}
	e.line("%s = %s;", e.lvalue(lhs), value)
}

// emitDefine emits a := statement.
func (e *emitter) emitDefine(s *ast.AssignStmt) {
	// v, ok := m[k]
	if len(s.Lhs) == 2 && len(s.Rhs) == 1 {
		if m, k, ok := e.mapIndexParts(s.Rhs[0]); ok {
			t := e.tmpName()
			e.line("auto %s = go_map_get(%s, %s);", t, e.expr(m), e.expr(k))
			e.defineOrAssign(s.Lhs[0], t+".first")
			e.defineOrAssign(s.Lhs[1], t+".second")
			return
		}
		if ta, ok := s.Rhs[0].(*ast.TypeAssertExpr); ok {
			t := e.tmpName()
			target := e.assertTargetType(ta)
			e.line("auto %s = go_assert_ok<%s>(%s);", t, e.cppType(target), e.expr(ta.X))
			e.defineOrAssign(s.Lhs[0], t+".first")
			e.defineOrAssign(s.Lhs[1], t+".second")
			return
		}
	}
	// a, b := f()
	if len(s.Rhs) == 1 && e.isTupleExpr(s.Rhs[0]) {
		t := e.tmpName()
		e.line("auto %s = %s;", t, e.expr(s.Rhs[0]))
		for i, l := range s.Lhs {
			if isBlank(l) {
				continue
			}
			e.defineOrAssign(l, fmt.Sprintf("std::get<%d>(%s)", i, t))
		}
		return
	}
	for i := range s.Lhs {
		if i >= len(s.Rhs) {
			break
		}
		if isBlank(s.Lhs[i]) {
			e.line("(void)(%s);", e.expr(s.Rhs[i]))
			continue
		}
		e.defineOrAssign(s.Lhs[i], e.coerce(s.Rhs[i], e.typeOf(s.Lhs[i])))
	}
}

// defineOrAssign declares a new local or assigns an existing one, depending
// on which side of := the identifier is.
func (e *emitter) defineOrAssign(lhs ast.Expr, value string) {
	id, ok := lhs.(*ast.Ident)
	if !ok {
		e.line("%s = %s;", e.lvalue(lhs), value)
		return
	}
	if obj := e.info.Defs[id]; obj != nil {
		e.declareLocalWith(obj, value)
		return
	}
	obj := e.info.Uses[id]
	e.line("%s = %s;", e.localRef(obj), value)
}

// declareLocalWith declares a local object, initializing it with value.
func (e *emitter) declareLocalWith(obj types.Object, value string) {
	name := e.uniqueLocal(obj.Name())
	e.names[obj] = name
	if e.heapVars[obj] {
		e.line("%s* %s = gc_new<%s>(%s);", e.cppType(obj.Type()), name, e.cppType(obj.Type()), value)
		return
	}
	e.line("%s %s = %s;", e.cppType(obj.Type()), name, value)
}

// declareLocal declares a local object with its zero value.
func (e *emitter) declareLocal(obj types.Object) string {
	name := e.uniqueLocal(obj.Name())
	e.names[obj] = name
	if e.heapVars[obj] {
		e.line("%s* %s = gc_new<%s>();", e.cppType(obj.Type()), name, e.cppType(obj.Type()))
		return name
	}
	e.line("%s %s{};", e.cppType(obj.Type()), name)
	return name
}

func isBlank(x ast.Expr) bool {
	id, ok := x.(*ast.Ident)
	return ok && id.Name == "_"
}

// assertTargetType returns T of x.(T).
func (e *emitter) assertTargetType(ta *ast.TypeAssertExpr) types.Type {
	if ta.Type == nil {
		e.errorf(ta.Pos(), "type switches are not supported")
		return types.Typ[types.Int]
	}
	return e.typeOf(ta.Type)
}

// emitReturn emits a return statement, coercing results to the signature.
func (e *emitter) emitReturn(s *ast.ReturnStmt) {
	results := e.fn.sig.Results()
	if len(s.Results) == 0 {
		if results.Len() == 0 {
			e.line("return;")
			return
		}
		var parts []string
		for _, obj := range e.fn.results {
			if obj == nil {
				e.errorf(s.Pos(), "bare return with unnamed results")
				e.line("return;")
				return
			}
			parts = append(parts, e.localRef(obj))
		}
		if len(parts) == 1 {
			e.line("return %s;", parts[0])
		} else {
			e.line("return std::make_tuple(%s);", strings.Join(parts, ", "))
		}
		return
	}
	if len(s.Results) == 1 && results.Len() > 1 {
		e.line("return %s;", e.expr(s.Results[0]))
		return
	}
	if results.Len() == 1 {
		e.line("return %s;", e.coerce(s.Results[0], results.At(0).Type()))
		return
	}
	var parts []string
	for i, r := range s.Results {
		parts = append(parts, e.coerce(r, results.At(i).Type()))
	}
	e.line("return std::make_tuple(%s);", strings.Join(parts, ", "))
}

// emitIf emits an if statement with its optional init statement.
func (e *emitter) emitIf(s *ast.IfStmt) {
	e.line("{")
	e.indent++
	if s.Init != nil {
		e.emitStmt(s.Init)
	}
	e.emitIfChain(s.Cond, s.Body, s.Else)
	e.indent--
	e.line("}")
}

// emitIfChain emits if (cond) { ... } else { ... } recursively.
func (e *emitter) emitIfChain(cond ast.Expr, body *ast.BlockStmt, els ast.Stmt) {
	e.line("if (%s) {", e.expr(cond))
	e.indent++
	e.emitBlockContents(body)
	e.indent--
	switch el := els.(type) {
	case nil:
		e.line("}")
	case *ast.BlockStmt:
		e.line("} else {")
		e.indent++
		e.emitBlockContents(el)
		e.indent--
		e.line("}")
	case *ast.IfStmt:
		e.line("} else {")
		e.indent++
		e.emitIf(el)
		e.indent--
		e.line("}")
	default:
		e.errorf(els.Pos(), "unsupported else statement %T", els)
		e.line("}")
	}
}

// emitFor emits a regular for loop. The post statement runs after a
// generated continue label, so goto-based continue keeps Go semantics.
func (e *emitter) emitFor(s *ast.ForStmt, goLabel string) {
	brk := e.labelName() + "_break"
	cont := e.labelName() + "_cont"
	e.branches = append(e.branches, branchTarget{goLabel: goLabel, breakTo: brk, continueTo: cont})
	e.line("{")
	e.indent++
	if s.Init != nil {
		e.emitStmt(s.Init)
	}
	cond := "true"
	if s.Cond != nil {
		cond = e.expr(s.Cond)
	}
	e.line("for (; %s; ) {", cond)
	e.indent++
	e.emitBlockContents(s.Body)
	e.line("%s: ;", cont)
	if s.Post != nil {
		e.emitStmt(s.Post)
	}
	e.indent--
	e.line("}")
	e.indent--
	e.line("}")
	e.line("%s: ;", brk)
	e.branches = e.branches[:len(e.branches)-1]
}

// emitRange emits a range loop over a slice, array, map or string.
func (e *emitter) emitRange(s *ast.RangeStmt, goLabel string) {
	brk := e.labelName() + "_break"
	cont := e.labelName() + "_cont"
	e.branches = append(e.branches, branchTarget{goLabel: goLabel, breakTo: brk, continueTo: cont})
	defer func() { e.branches = e.branches[:len(e.branches)-1] }()

	xt := e.typeOf(s.X)
	if xt == nil {
		e.errorf(s.Pos(), "could not determine range expression type")
		return
	}
	r := e.tmpName()
	e.line("{")
	e.indent++
	e.line("auto %s = %s;", r, e.expr(s.X))
	switch u := xt.Underlying().(type) {
	case *types.Slice:
		i := e.tmpName()
		e.line("for (std::ptrdiff_t %s = 0; %s < %s.len; ++%s) {", i, i, r, i)
		e.indent++
		e.rangeKeyVar(s, i)
		e.rangeValueVar(s, fmt.Sprintf("%s[%s]", r, i), u.Elem())
		e.emitBlockContents(s.Body)
		e.line("%s: ;", cont)
		e.indent--
		e.line("}")
	case *types.Array:
		i := e.tmpName()
		e.line("for (std::ptrdiff_t %s = 0; %s < %d; ++%s) {", i, i, u.Len(), i)
		e.indent++
		e.rangeKeyVar(s, i)
		e.rangeValueVar(s, fmt.Sprintf("%s[%s]", r, i), u.Elem())
		e.emitBlockContents(s.Body)
		e.line("%s: ;", cont)
		e.indent--
		e.line("}")
	case *types.Map:
		e.line("for (auto& %s_kv : %s) {", r, r)
		e.indent++
		if s.Key != nil && !isBlank(s.Key) {
			e.rangeVarDecl(s, s.Key, fmt.Sprintf("%s_kv.first", r), u.Key())
		}
		if s.Value != nil && !isBlank(s.Value) {
			e.rangeVarDecl(s, s.Value, fmt.Sprintf("%s_kv.second", r), u.Elem())
		}
		e.emitBlockContents(s.Body)
		e.line("%s: ;", cont)
		e.indent--
		e.line("}")
	case *types.Basic:
		if u.Kind() != types.String {
			e.errorf(s.Pos(), "range over %s is not supported", xt)
			e.line("}")
			e.indent--
			e.line("}")
			e.line("%s: ;", brk)
			return
		}
		e.line("for (std::ptrdiff_t %s_i = 0; %s_i < static_cast<std::ptrdiff_t>(%s.size()); ) {", r, r, r)
		e.indent++
		e.line("auto [%s_ch, %s_sz] = go_decode_rune(%s, %s_i);", r, r, r, r)
		if s.Key != nil && !isBlank(s.Key) {
			e.rangeVarDecl(s, s.Key, fmt.Sprintf("%s_i", r), types.Typ[types.Int])
		}
		if s.Value != nil && !isBlank(s.Value) {
			e.rangeVarDecl(s, s.Value, fmt.Sprintf("%s_ch", r), types.Typ[types.Int32])
		}
		e.line("%s_i += %s_sz;", r, r)
		e.emitBlockContents(s.Body)
		e.line("%s: ;", cont)
		e.indent--
		e.line("}")
	default:
		e.errorf(s.Pos(), "range over %s is not supported", xt)
	}
	e.indent--
	e.line("}")
	e.line("%s: ;", brk)
}

// rangeKeyVar assigns the range key (index).
func (e *emitter) rangeKeyVar(s *ast.RangeStmt, index string) {
	if s.Key != nil && !isBlank(s.Key) {
		e.rangeVarDecl(s, s.Key, index, types.Typ[types.Int])
	}
}

// rangeValueVar assigns the range value.
func (e *emitter) rangeValueVar(s *ast.RangeStmt, value string, typ types.Type) {
	if s.Value != nil && !isBlank(s.Value) {
		e.rangeVarDecl(s, s.Value, value, typ)
	}
}

// rangeVarDecl declares or assigns one range variable.
func (e *emitter) rangeVarDecl(s *ast.RangeStmt, x ast.Expr, value string, typ types.Type) {
	id, ok := x.(*ast.Ident)
	if !ok {
		return
	}
	if s.Tok == token.DEFINE {
		obj := e.info.Defs[id]
		if obj == nil {
			return
		}
		e.declareLocalWith(obj, value)
		return
	}
	obj := e.info.Uses[id]
	if obj == nil {
		return
	}
	e.line("%s = %s;", e.localRef(obj), value)
}

// emitSwitch lowers a Go switch to a goto chain over labeled case bodies.
func (e *emitter) emitSwitch(s *ast.SwitchStmt, goLabel string) {
	end := e.labelName() + "_swend"
	e.branches = append(e.branches, branchTarget{goLabel: goLabel, breakTo: end})
	defer func() { e.branches = e.branches[:len(e.branches)-1] }()

	e.line("{")
	e.indent++
	if s.Init != nil {
		e.emitStmt(s.Init)
	}
	tag := ""
	if s.Tag != nil {
		tag = e.tmpName()
		e.line("auto %s = %s;", tag, e.expr(s.Tag))
	}

	var clauses []*ast.CaseClause
	for _, stmt := range s.Body.List {
		clauses = append(clauses, stmt.(*ast.CaseClause))
	}
	labels := make([]string, len(clauses))
	for i := range clauses {
		labels[i] = e.labelName() + "_case"
	}

	// condition dispatch
	defaultLabel := end
	for i, clause := range clauses {
		if clause.List == nil {
			defaultLabel = labels[i]
			continue
		}
		for _, cond := range clause.List {
			var condExpr string
			if s.Tag != nil {
				condExpr = fmt.Sprintf("(%s == %s)", tag, e.coerce(cond, e.typeOf(s.Tag)))
			} else {
				condExpr = "(" + e.expr(cond) + ")"
			}
			e.line("if %s goto %s;", condExpr, labels[i])
		}
	}
	e.line("goto %s;", defaultLabel)

	// case bodies; fallthrough falls into the next label naturally
	for i, clause := range clauses {
		e.line("%s: ;", labels[i])
		e.indent++
		hasFallthrough := false
		if len(clause.Body) > 0 {
			if br, ok := clause.Body[len(clause.Body)-1].(*ast.BranchStmt); ok && br.Tok == token.FALLTHROUGH {
				hasFallthrough = true
			}
		}
		for _, stmt := range clause.Body {
			if br, ok := stmt.(*ast.BranchStmt); ok && br.Tok == token.FALLTHROUGH {
				continue
			}
			e.emitStmt(stmt)
		}
		if !hasFallthrough {
			e.line("goto %s;", end)
		}
		e.indent--
	}
	e.indent--
	e.line("}")
	e.line("%s: ;", end)
}

// emitBranch emits break/continue/goto/fallthrough.
func (e *emitter) emitBranch(s *ast.BranchStmt) {
	label := ""
	if s.Label != nil {
		label = s.Label.Name
	}
	switch s.Tok {
	case token.BREAK:
		if target, ok := e.findBranch(label, false); ok {
			e.line("goto %s;", target)
		} else {
			e.errorf(s.Pos(), "invalid break statement")
		}
	case token.CONTINUE:
		if target, ok := e.findBranch(label, true); ok {
			e.line("goto %s;", target)
		} else {
			e.errorf(s.Pos(), "invalid continue statement")
		}
	case token.GOTO:
		e.line("goto %s;", cppLabel(label))
	case token.FALLTHROUGH:
		// handled by emitSwitch
	default:
		e.errorf(s.Pos(), "unsupported branch statement %s", s.Tok)
	}
}

// findBranch locates the break/continue target for a branch statement.
func (e *emitter) findBranch(goLabel string, isContinue bool) (string, bool) {
	for i := len(e.branches) - 1; i >= 0; i-- {
		b := e.branches[i]
		if goLabel != "" && b.goLabel != goLabel {
			continue
		}
		if isContinue {
			if b.continueTo != "" {
				return b.continueTo, true
			}
			continue
		}
		if b.breakTo != "" {
			return b.breakTo, true
		}
	}
	return "", false
}

// cppLabel is the C++ label for a Go label.
func cppLabel(name string) string {
	return "_l_" + cppIdent(name)
}

// emitLabeled emits a labeled statement, routing labeled break/continue.
func (e *emitter) emitLabeled(s *ast.LabeledStmt) {
	switch inner := s.Stmt.(type) {
	case *ast.ForStmt:
		e.line("%s: ;", cppLabel(s.Label.Name))
		e.emitFor(inner, s.Label.Name)
	case *ast.RangeStmt:
		e.line("%s: ;", cppLabel(s.Label.Name))
		e.emitRange(inner, s.Label.Name)
	case *ast.SwitchStmt:
		e.line("%s: ;", cppLabel(s.Label.Name))
		e.emitSwitch(inner, s.Label.Name)
	default:
		e.line("%s: ;", cppLabel(s.Label.Name))
		e.emitStmt(s.Stmt)
	}
}

// emitDefer emits a defer statement by pushing a closure onto the defer
// chain declared at the top of the function.
func (e *emitter) emitDefer(s *ast.DeferStmt) {
	call := s.Call
	if lit, ok := call.Fun.(*ast.FuncLit); ok {
		e.line("_defer.push([&]() {")
		e.indent++
		e.emitClosureBody(lit)
		e.indent--
		e.line("});")
		return
	}
	var temps []string
	// hoist the function value / receiver and every argument, matching Go's
	// "arguments are evaluated at defer time" rule
	funExpr := call.Fun
	var invoke string
	if sel, ok := funExpr.(*ast.SelectorExpr); ok && e.info.Selections[sel] != nil {
		recv := e.tmpName()
		e.line("auto %s = %s;", recv, e.expr(sel.X))
		temps = append(temps, recv)
		var args []string
		for _, arg := range call.Args {
			t := e.tmpName()
			e.line("auto %s = %s;", t, e.expr(arg))
			temps = append(temps, t)
			args = append(args, t)
		}
		invoke = e.methodCallString(sel, recv, args)
	} else {
		invoke = e.expr(funExpr)
		var args []string
		for _, arg := range call.Args {
			t := e.tmpName()
			e.line("auto %s = %s;", t, e.expr(arg))
			temps = append(temps, t)
			args = append(args, t)
		}
		invoke = invoke + "(" + strings.Join(args, ", ") + ")"
	}
	e.line("_defer.push([=]() { %s; });", invoke)
	_ = temps
}

// emitDeclStmt emits local var/const/type declarations.
func (e *emitter) emitDeclStmt(s *ast.DeclStmt) {
	gd, ok := s.Decl.(*ast.GenDecl)
	if !ok {
		e.errorf(s.Pos(), "unsupported declaration statement")
		return
	}
	for _, spec := range gd.Specs {
		switch gd.Tok {
		case token.VAR:
			vs := spec.(*ast.ValueSpec)
			e.emitLocalVar(vs)
		case token.CONST:
			vs := spec.(*ast.ValueSpec)
			for _, id := range vs.Names {
				obj, _ := e.info.Defs[id].(*types.Const)
				if obj == nil || id.Name == "_" {
					continue
				}
				name := e.uniqueLocal(obj.Name())
				e.names[obj] = name
				e.line("const %s %s = %s;", e.cppType(obj.Type()), name, e.constantExpr(obj.Val(), obj.Type()))
			}
		case token.TYPE:
			ts := spec.(*ast.TypeSpec)
			e.emitLocalType(ts)
		}
	}
}

// emitLocalVar emits a local var declaration.
func (e *emitter) emitLocalVar(vs *ast.ValueSpec) {
	if len(vs.Values) == 0 {
		for _, id := range vs.Names {
			obj, _ := e.info.Defs[id].(*types.Var)
			if obj == nil || id.Name == "_" {
				continue
			}
			e.declareLocal(obj)
		}
		return
	}
	// a, b := / a, b = with explicit var
	if len(vs.Values) == 1 && e.isTupleExpr(vs.Values[0]) {
		t := e.tmpName()
		e.line("auto %s = %s;", t, e.expr(vs.Values[0]))
		for i, id := range vs.Names {
			if id.Name == "_" {
				continue
			}
			obj := e.info.Defs[id]
			if obj == nil {
				continue
			}
			e.declareLocalWith(obj, fmt.Sprintf("std::get<%d>(%s)", i, t))
		}
		return
	}
	for i, id := range vs.Names {
		obj, _ := e.info.Defs[id].(*types.Var)
		if obj == nil || id.Name == "_" {
			if i < len(vs.Values) {
				e.line("(void)(%s);", e.expr(vs.Values[i]))
			}
			continue
		}
		value := e.zeroValue(obj.Type())
		if i < len(vs.Values) {
			value = e.coerce(vs.Values[i], obj.Type())
		}
		e.declareLocalWith(obj, value)
	}
}

// emitLocalType emits a type declaration inside a function.
func (e *emitter) emitLocalType(ts *ast.TypeSpec) {
	obj, _ := e.info.Defs[ts.Name].(*types.TypeName)
	if obj == nil {
		return
	}
	name := e.uniqueLocal(ts.Name.Name)
	e.names[obj] = name
	if _, ok := ts.Type.(*ast.StructType); ok {
		st, _ := obj.Type().Underlying().(*types.Struct)
		if st != nil {
			e.emitStructDef(name, st)
		}
		return
	}
	var target types.Type
	if tv, ok := e.info.Types[ts.Type]; ok {
		target = tv.Type
	}
	if target != nil {
		e.line("using %s = %s;", name, e.cppType(target))
	}
}

// emitClosureBody emits the body of a func literal (used by defer).
func (e *emitter) emitClosureBody(lit *ast.FuncLit) {
	savedFn := e.fn
	savedUsed := e.localUsed
	e.localUsed = map[string]int{}
	e.fn = &funcContext{sig: e.typeOf(lit).Underlying().(*types.Signature)}
	hasDefer := blockHasDefer(lit.Body)
	if hasDefer {
		e.line("go_defer_chain _defer;")
	}
	e.emitBlockContents(lit.Body)
	e.fn = savedFn
	e.localUsed = savedUsed
}

// blockHasDefer reports whether a block contains a defer statement that
// belongs to this function (nested func literals excluded).
func blockHasDefer(b *ast.BlockStmt) bool {
	if b == nil {
		return false
	}
	found := false
	ast.Inspect(b, func(n ast.Node) bool {
		if found {
			return false
		}
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if _, ok := n.(*ast.DeferStmt); ok {
			found = true
			return false
		}
		return true
	})
	return found
}
