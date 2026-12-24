// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"reflect"
	"slices"
	"strings"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/reflectdata"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/goobj"
	"cmd/internal/src"
)

// Check the declaration-only archive again after reading the typed IR.
// A declaration provides a signature for type checking, never a callable
// entry point or an ownership summary.
func checkReflectionDecls(pkg *ir.Package) {
	for _, x := range pkg.Externs {
		if x.Op() == ir.ONAME && x.Class == ir.PEXTERN {
			reject(x, "static reflection cannot contain package storage")
		}
	}
	if len(pkg.Inits) != 0 {
		base.ErrorfAt(src.NoXPos, 0, "ownership: unexpected static reflection initialization")
	}
	for _, fn := range pkg.Funcs {
		if len(fn.Body) != 0 || fn.Pragma != 0 || fn.Sym().Linkname != "" {
			reject(fn, "static reflection cannot contain executable code")
			continue
		}
		markIntrinsic(pkg, fn)
	}
	for _, dep := range pkg.Imports {
		if dep.Lookup(".inittask").Def != nil {
			base.ErrorfAt(src.NoXPos, 0, "ownership: static reflection requires initialization of %q", dep.Path)
		}
	}
	pkg.Funcs = nil
	// There is no expression left that can access an unsafe operand.
	// Type descriptors keep their full upstream signatures in export
	// data. As for other type-only imports, initialization and all uses
	// have been checked before removing any executable dependency.
	metadata := func(path string) bool {
		return path == "unsafe" || path == "internal/abi" || path == "internal/runtime/maps"
	}
	pkg.Imports = slices.DeleteFunc(pkg.Imports, func(p *types.Pkg) bool { return metadata(p.Path) })
	base.Ctxt.Imports = slices.DeleteFunc(base.Ctxt.Imports, func(p goobj.ImportedPkg) bool { return metadata(p.Pkg) })
}

// A static reflection query carries the concrete compiler type and the
// original expression to evaluate. No runtime Type or Value is created.
// A Field descriptor retains the actual declaration, including its tag.
type reflectionQuery struct {
	typ   *types.Type
	input ir.Node
	field *types.Field
}

func reflectionType(t *types.Type, names ...string) bool {
	return t != nil && t.Sym() != nil && t.Sym().Pkg != nil && t.Sym().Pkg.Path == "reflect" && slices.Contains(names, t.Sym().Name)
}

// Only exact, synchronous calls can be replaced. Leave calls with hidden
// initializers or a deferred invocation to the ordinary rejection path.
func reflectionMethod(n ir.Node) (ir.Node, string, ir.Nodes) {
	call, ok := n.(*ir.CallExpr)
	if !ok || call.GoDefer || call.IsDDD || call.DeferAt != nil || call.RType != nil || len(call.KeepAlive) != 0 {
		return nil, "", nil
	}
	s, ok := call.Fun.(*ir.SelectorExpr)
	if !ok || s.Sel == nil || s.Selection == nil || len(s.Init()) != 0 {
		return nil, "", nil
	}
	if call.Op() == ir.OCALLINTER && s.Op() == ir.ODOTINTER && reflectionType(s.X.Type(), "Type") {
		recv := s.X
		if len(call.Init()) != 0 {
			// The frontend binds a nontrivial interface receiver in the
			// initializer of this call. Account for that complete assignment.
			x, ok := recv.(*ir.Name)
			if !ok || !x.AutoTemp() || x.Addrtaken() || x.IsClosureVar() || x.Class != ir.PAUTO || len(call.Init()) != 1 {
				return nil, "", nil
			}
			as, ok := call.Init()[0].(*ir.AssignStmt)
			if !ok || as.Op() != ir.OAS || as.X != x || as.Y == nil || as.Y.Type() != x.Type() || !recordDecl(as, x) {
				return nil, "", nil
			}
			recv = as.Y
		}
		return recv, s.Sel.Name, call.Args
	}
	if len(call.Init()) == 0 && call.Op() == ir.OCALLFUNC && s.Op() == ir.OMETHEXPR && len(call.Args) > 0 {
		x := call.Args[0]
		if reflectionType(x.Type(), "Value", "Kind", "StructTag", "StructField") {
			return x, s.Sel.Name, call.Args[1:]
		}
	}
	return nil, "", nil
}

// A checked template may forward its interface parameter to one of
// these operations. Only its concrete instance can answer the query.
func reflectionIntrinsic(fn *ir.Func) bool {
	if fn == nil || fn.Sym() == nil || fn.Sym().Pkg == nil || fn.Sym().Pkg.Path != "reflect" || fn.Sym().Linkname != "" {
		return false
	}
	sig := fn.Type()
	if sig.Recv() != nil || sig.IsVariadic() || sig.HasShape() || sig.NumParams() != 1 || !sig.Param(0).Type.IsEmptyInterface() || sig.NumResults() != 1 {
		return false
	}
	t := sig.Result(0).Type
	return fn.Sym().Name == "TypeOf" && reflectionType(t, "Type") && t.IsInterface() || fn.Sym().Name == "ValueOf" && reflectionType(t, "Value") && t.IsStruct()
}

func reflectedOperand(n ir.Node) ir.Node {
	call, ok := n.(*ir.CallExpr)
	if !ok || call.GoDefer || call.IsDDD || call.DeferAt != nil || len(call.KeepAlive) != 0 || call.RType != nil || len(call.Init()) != 0 || len(call.Fun.Init()) != 0 || len(call.Args) != 1 || !reflectionIntrinsic(directTarget(n)) {
		return nil
	}
	if x, ok := call.Args[0].(*ir.Name); ok && x.Class == ir.PPARAM && !x.Type().IsInterface() && !x.Type().HasShape() && !x.Addrtaken() && !x.IsClosureVar() {
		return x
	}
	box, ok := call.Args[0].(*ir.ConvExpr)
	if !ok || box.Op() != ir.OCONVIFACE || !box.Type().IsEmptyInterface() || len(box.Init()) != 0 || box.ElemRType != nil || box.ElemElemRType != nil {
		return nil
	}
	t := box.X.Type()
	if t.IsInterface() || t.HasShape() || t.IsUntyped() {
		return nil
	}
	return box.X
}

func valueGetter(name string, t *types.Type) bool {
	switch name {
	case "Bool":
		return t.IsBoolean()
	case "Int":
		return t.IsSigned()
	case "Uint":
		return t.IsInteger() && !t.IsSigned()
	case "String":
		return t.IsString()
	}
	return false
}

type reflectionBindings struct {
	names      map[*ir.Name]reflectionQuery
	captured   ir.NameSet
	limits     map[*ir.Name]int64
	operations map[reflectionResult]*ir.Func
	fields     map[reflectionProjection]*ir.Func

	// While resolving one indexed projection, substitute only the exact
	// Field call. All outer operations use the ordinary constant folder.
	at       ir.Node
	selected reflectionQuery
}

type reflectionResult struct {
	arg, second, result *types.Type
	value               string
}

func reflectionConstant(x ir.Node) bool {
	if x.Op() == ir.OLITERAL && len(x.Init()) == 0 {
		return true
	}
	for len(x.Init()) == 0 {
		if ir.IsNil(x) {
			return true
		}
		conv, ok := x.(*ir.ConvExpr)
		if !ok || conv.Op() != ir.OCONVNOP && conv.Op() != ir.OCONV {
			return false
		}
		x = conv.X
	}
	return false
}

// Evaluate the original arguments at the call site. In particular a call
// in a short-circuit expression must stay conditional. A typed helper
// lets the existing call, loan and unwind passes check each operand even
// when the answer is a constant. Share it across all equivalent queries.
func (b reflectionBindings) result(n ir.Node, v constant.Value, args ...ir.Node) ir.Node {
	pos := n.Pos()
	key := reflectionResult{result: n.Type(), value: v.ExactString()}
	var inputs ir.Nodes
	for _, arg := range args {
		if arg == nil || reflectionConstant(arg) {
			continue
		}
		inputs = append(inputs, arg)
	}
	lit := ir.NewBasicLit(pos, key.result, v)
	if len(inputs) == 0 {
		return lit
	}
	key.arg = inputs[0].Type()
	if len(inputs) == 2 {
		key.second = inputs[1].Type()
	}
	fn := b.operations[key]
	if fn == nil {
		var params []*types.Field
		for i, arg := range inputs {
			params = append(params, types.NewField(pos, typecheck.LookupNum("v", i), arg.Type()))
		}
		results := []*types.Field{types.NewField(pos, nil, n.Type())}
		fn = ir.NewFunc(pos, pos, typecheck.LookupNum(".ownershipReflect.", len(b.operations)), types.NewSignature(nil, params, results))
		typecheck.DeclFunc(fn)
		fn.Body = ir.Nodes{typecheck.Stmt(ir.NewReturnStmt(pos, ir.Nodes{lit}))}
		typecheck.FinishFuncBody()
		b.operations[key] = fn
	}
	return typecheck.Call(pos, fn.Nname, inputs, false)
}

func (b reflectionBindings) query(n ir.Node) (reflectionQuery, bool) {
	if n != nil && n == b.at {
		return b.selected, true
	}
	if x, ok := n.(*ir.Name); ok {
		q, found := b.names[x]
		return q, found
	}
	if x := reflectedOperand(n); x != nil {
		return reflectionQuery{typ: x.Type(), input: x}, true
	}
	if s, ok := n.(*ir.SelectorExpr); ok && s.Op() == ir.ODOT && s.Sel.Name == "Type" && reflectionType(s.X.Type(), "StructField") && len(s.Init()) == 0 {
		q, ok := b.query(s.X)
		if ok && q.field != nil {
			q.field = nil
			return q, true
		}
	}
	x, name, args := reflectionMethod(n)
	if x == nil {
		return reflectionQuery{}, false
	}
	q, ok := b.query(x)
	if !ok {
		return reflectionQuery{}, false
	}
	t := q.typ
	switch name {
	case "Type":
		if reflectionType(x.Type(), "Value") && len(args) == 0 {
			return q, true
		}
	case "Elem":
		if reflectionType(x.Type(), "Type") && len(args) == 0 && (t.IsPtr() || t.IsSlice() || t.IsMap() || t.IsChan() || t.IsArray()) {
			q.typ = t.Elem()
			return q, true
		}
	case "Key":
		if t.IsMap() && len(args) == 0 {
			q.typ = t.Key()
			return q, true
		}
	case "Field":
		if len(args) == 1 && t.IsStruct() && len(args[0].Init()) == 0 {
			i := bound(args[0], -1)
			if i >= 0 && i < int64(t.NumFields()) {
				types.CalcSize(t)
				f := t.Field(int(i))
				if reflectionType(x.Type(), "Type") {
					q.field = f
				} else if reflectionType(x.Type(), "Value") && q.input != nil && q.input.Type() == t && f.Sym != nil && !f.Sym.IsBlank() {
					q.input = typecheck.DotField(n.Pos(), q.input, int(i))
				} else {
					return reflectionQuery{}, false
				}
				q.typ = f.Type
				return q, true
			}
		}
	}
	return reflectionQuery{}, false
}

func (b reflectionBindings) fold(n ir.Node) ir.Node {
	if eq, ok := n.(*ir.BinaryExpr); ok && (eq.Op() == ir.OEQ || eq.Op() == ir.ONE) && len(eq.Init()) == 0 && reflectionType(eq.X.Type(), "Type") && reflectionType(eq.Y.Type(), "Type") {
		left, ok1 := b.query(eq.X)
		right, ok2 := b.query(eq.Y)
		if ok1 && ok2 {
			return b.result(n, constant.MakeBool(types.Identical(left.typ, right.typ) == (eq.Op() == ir.OEQ)), left.input, right.input)
		}
	}
	if s, ok := n.(*ir.SelectorExpr); ok && s.Op() == ir.ODOT && len(s.Init()) == 0 && reflectionType(s.X.Type(), "StructField") {
		q, ok := b.query(s.X)
		if !ok || q.field == nil {
			return nil
		}
		f := q.field
		switch s.Sel.Name {
		case "Name":
			if f.Sym != nil {
				return b.result(n, constant.MakeString(f.Sym.Name), q.input)
			}
		case "Offset":
			return b.result(n, constant.MakeInt64(f.Offset), q.input)
		case "Anonymous":
			return b.result(n, constant.MakeBool(f.Embedded != 0), q.input)
		case "Tag":
			return b.result(n, constant.MakeString(f.Note), q.input)
		}
	}
	x, name, args := reflectionMethod(n)
	if x == nil {
		return nil
	}
	if reflectionType(x.Type(), "Kind") && name == "String" && len(args) == 0 {
		if ir.IsConst(x, constant.Int) && len(x.Init()) == 0 {
			return b.result(n, constant.MakeString(reflect.Kind(ir.Uint64Val(x)).String()))
		}
		if recv, method, in := reflectionMethod(x); recv != nil && method == "Kind" && len(in) == 0 {
			if q, ok := b.query(recv); ok {
				k := reflect.Kind(reflectdata.ABIKindOfType(q.typ))
				return b.result(n, constant.MakeString(k.String()), q.input)
			}
		}
	}
	if reflectionType(x.Type(), "StructTag") && name == "Get" && len(args) == 1 && ir.IsConst(args[0], constant.String) && len(args[0].Init()) == 0 && len(x.Init()) == 0 {
		key := ir.StringVal(args[0])
		if ir.IsConst(x, constant.String) {
			return b.result(n, constant.MakeString(reflect.StructTag(ir.StringVal(x)).Get(key)))
		}
		if s, ok := x.(*ir.SelectorExpr); ok && s.Op() == ir.ODOT && s.Sel.Name == "Tag" && reflectionType(s.X.Type(), "StructField") {
			if q, ok := b.query(s.X); ok && q.field != nil {
				return b.result(n, constant.MakeString(reflect.StructTag(q.field.Note).Get(key)), q.input)
			}
		}
	}
	if len(args) != 0 {
		return nil
	}
	q, ok := b.query(x)
	if !ok {
		return nil
	}
	t := q.typ
	if reflectionType(x.Type(), "StructField") && name == "IsExported" && q.field != nil && q.field.Sym != nil {
		return b.result(n, constant.MakeBool(types.IsExported(q.field.Sym.Name)), q.input)
	}
	if reflectionType(x.Type(), "Value") {
		switch name {
		case "Bool", "Uint", "Int", "String":
			if q.input != nil && valueGetter(name, t) {
				return typecheck.Conv(q.input, n.Type())
			}
			return nil
		case "Len":
			if t.IsArray() {
				return b.result(n, constant.MakeInt64(t.NumElem()), q.input)
			}
			if q.input != nil && (t.IsString() || t.IsSlice() || t.IsMap() || t.IsChan()) {
				return typecheck.Expr(ir.NewUnaryExpr(n.Pos(), ir.OLEN, q.input))
			}
		case "IsValid":
			return b.result(n, constant.MakeBool(true), q.input)
		}
	}
	switch name {
	case "Kind":
		return b.result(n, constant.MakeUint64(uint64(reflectdata.ABIKindOfType(t))), q.input)
	case "String":
		return b.result(n, constant.MakeString(t.NameString()), q.input)
	case "Name":
		s := ""
		if t.Sym() != nil {
			s = t.NameString()
			base, _, _ := strings.Cut(s, "[")
			s = s[strings.LastIndexByte(base, '.')+1:]
		}
		return b.result(n, constant.MakeString(s), q.input)
	case "PkgPath":
		path := ""
		if sym := t.Sym(); sym != nil && sym.Pkg != nil && sym.Pkg != types.BuiltinPkg {
			path = sym.Pkg.Path
		}
		return b.result(n, constant.MakeString(path), q.input)
	case "Size":
		return b.result(n, constant.MakeInt64(t.Size()), q.input)
	case "Align", "FieldAlign":
		return b.result(n, constant.MakeInt64(t.Alignment()), q.input)
	case "Comparable":
		if reflectionType(x.Type(), "Type") {
			return b.result(n, constant.MakeBool(types.IsComparable(t)), q.input)
		}
	case "Bits":
		if t.IsInteger() || t.IsFloat() || t.IsComplex() {
			return b.result(n, constant.MakeInt64(t.Size()*8), q.input)
		}
	case "Len":
		if t.IsArray() {
			return b.result(n, constant.MakeInt64(t.NumElem()), q.input)
		}
	case "NumField":
		if t.IsStruct() {
			// Reading an immutable private snapshot has no effects. Expose the
			// exact trip count to induction analysis even for v.NumField().
			if v, ok := x.(*ir.Name); ok && reflectionType(v.Type(), "Value") {
				q.input = nil
			}
			return b.result(n, constant.MakeInt64(int64(t.NumFields())), q.input)
		}
	}
	return nil
}

// bind records a single-assignment descriptor. Its initializer stays
// at the declaration, including on paths that never use the descriptor.
func (b reflectionBindings) bind(fn *ir.Func, n ir.Node, writes func() *ir.ReassignOracle) ir.Node {
	as, ok := n.(*ir.AssignStmt)
	if !ok || as.Op() != ir.OAS || !as.Def || as.Y == nil {
		return nil
	}
	x, ok := as.X.(*ir.Name)
	if !ok || !sourceName(fn, x) || x.Defn != as || !recordDecl(as, x) || x.Addrtaken() || b.captured.Has(x) {
		return nil
	}
	if !reflectionType(x.Type(), "Type", "StructField", "Value") || writes().Reassigned(x) {
		return nil
	}
	q, ok := b.query(as.Y)
	if !ok {
		return nil
	}
	var repl ir.Node
	if reflectionType(x.Type(), "Value") {
		if q.input == nil || !packageField(q.typ) {
			return nil
		}
		// ValueOf snapshots its operand. Keep a real private copy
		// even when a later statement overwrites the original.
		tmp := typecheck.TempAt(as.Pos(), fn, q.typ)
		repl = typecheck.Stmt(ir.NewAssignStmt(as.Pos(), tmp, q.input))
		q.input = tmp
	} else {
		repl = typecheck.Stmt(ir.NewBlockStmt(as.Pos(), nil))
		if q.input != nil && !reflectionConstant(q.input) {
			repl = typecheck.Stmt(ir.NewAssignStmt(as.Pos(), ir.BlankNode, q.input))
		}
		q.input = nil
	}
	b.names[x] = q
	return repl
}

// A loop-local index cannot escape to another lexical region. The
// induction proof excludes reassignment, address-taking and mutations
// through captured copies.
func (b reflectionBindings) loop(fn *ir.Func, n ir.Node) {
	switch loop := n.(type) {
	case *ir.ForStmt:
		if test, ok := loop.Cond.(*ir.BinaryExpr); ok && test.Op() == ir.OLT {
			if v := b.fold(test.Y); v != nil {
				test.Y = v
			}
			if i, limit := iterationSpace(fn, loop); i != nil {
				b.limits[i] = bound(limit, -1)
			}
		}
	case *ir.RangeStmt:
		if v := b.fold(loop.X); v != nil {
			loop.X = v
		}
		if i, ok := loop.Key.(*ir.Name); ok && loop.Def && loop.DistinctVars && i.Defn == loop && sourceName(fn, i) && i.Class == ir.PAUTO && loop.Value == nil && !writesCounter(loop.Body, i) {
			b.limits[i] = bound(loop.X, -1)
		}
	}
}

// Metadata cannot escape into the linked program. Turn each query into
// ordinary typed Go IR before borrowing and cleanup are checked.
func lowerReflection(pkg *ir.Package) {
	if types.PkgMap()["reflect"] == nil {
		return
	}
	// A closure refers to its own copy of a name. Do not remove its
	// defining slot while a capture can still refer to it.
	var captured ir.NameSet
	for _, fn := range pkg.Funcs {
		for _, x := range fn.ClosureVars {
			captured.Add(x.Canonical())
		}
	}
	operations := make(map[reflectionResult]*ir.Func)
	fields := make(map[reflectionProjection]*ir.Func)
	for _, fn := range pkg.Funcs {
		ir.WithFunc(fn, func() {
			b := reflectionBindings{
				names:      make(map[*ir.Name]reflectionQuery),
				captured:   captured,
				operations: operations,
				limits:     make(map[*ir.Name]int64),
				fields:     fields,
			}
			b.lower(fn)
		})
	}
}

func (b reflectionBindings) lower(fn *ir.Func) {
	writes := indexOracle(fn)
	replacements := make(map[ir.Node]ir.Node)
	ir.VisitList(fn.Body, func(n ir.Node) {
		if repl := b.bind(fn, n, writes); repl != nil {
			replacements[n] = repl
		}
	})
	// A call used as a complete statement can become a scalar expression.
	// Make the discard explicit so it remains a statement after folding.
	rewriteStatements(fn, func(n ir.Node) ir.Nodes {
		if recv, _, _ := reflectionMethod(n); recv != nil && n.(*ir.CallExpr).Fun.Type().NumResults() == 1 {
			return ir.Nodes{typecheck.Stmt(ir.NewAssignStmt(n.Pos(), ir.BlankNode, n))}
		}
		return nil
	})
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if n.Op() == ir.OGO || n.Op() == ir.ODEFER {
			return n
		}
		if repl := replacements[n]; repl != nil {
			n = repl
		}
		b.loop(fn, n)
		if v := b.fold(n); v != nil {
			n = v
		} else if v := b.project(n); v != nil {
			n = v
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	for i, stmt := range fn.Body {
		fn.Body[i] = edit(stmt)
	}
	ir.VisitList(fn.Body, func(n ir.Node) {
		if call, ok := n.(*ir.CallExpr); ok && reflectionIntrinsic(directTarget(call)) {
			reject(n, "reflection requires a statically resolved operand and operation")
		}
		if x, ok := n.(*ir.Name); ok {
			if x.Class == ir.PFUNC && reflectionIntrinsic(x.Func) && base.Errors() == 0 {
				reject(x, "reflection function requires a direct statically resolved call")
			}
			if _, bound := b.names[x]; bound {
				reject(n, "reflection result requires a statically resolved use")
			}
		}
	})
	fn.Dcl = slices.DeleteFunc(fn.Dcl, func(x *ir.Name) bool { _, bound := b.names[x]; return bound })
}
