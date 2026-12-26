// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"go/token"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A plan retains the original constructor's names. Each forwarding
// declaration maps them to its own formals and constants. Never combine
// an actual expression with a field until the caller has saved all the
// arguments, including unused and repeated ones.
type construction struct {
	origin    *ir.Func
	literal   *ir.AddrExpr
	inputs    map[*ir.Name]constructionInput
	guard     *ir.Name
	asserted  *ir.Name
	condition ir.Node
	setup     ir.Nodes
}

// A forwarding edge supplies either a saved argument or a constant.
type constructionInput struct {
	slot    int
	literal ir.Node
}

func collectTrees(pkg *ir.Package) (map[*ir.Func]*construction, map[*ir.Func]*recordInit) {
	initializers := make(map[*ir.Func]*recordInit)
	for _, fn := range pkg.Funcs {
		method := pkg.OwnershipMethodOrigins[fn]
		if method == nil {
			method = fn
		}
		if initializerMethod(method) {
			if init := initializerBody(fn); init != nil {
				initializers[fn] = init
				markTemplate(pkg, fn)
			}
		}
	}
	trees := make(map[*ir.Func]*construction)
	for _, fn := range pkg.Funcs {
		addr := treeConstructor(fn)
		if addr == nil {
			addr = interfaceFactory(fn)
		}
		if addr == nil {
			addr = chainConstructor(fn)
		}
		plan := &construction{origin: fn, literal: addr}
		if addr == nil && !plan.prepare(initializers) {
			continue
		}
		plan.inputs = make(map[*ir.Name]constructionInput)
		for i, p := range fn.Type().Params() {
			if x, ok := p.Nname.(*ir.Name); ok {
				plan.inputs[x] = constructionInput{slot: i}
			}
		}
		trees[fn] = plan
		markTemplate(pkg, fn)
	}
	if len(trees) != 0 {
		ir.VisitFuncsBottomUp(pkg.Funcs, func(group []*ir.Func, recursive bool) {
			if recursive {
				return
			}
			for _, fn := range group {
				if plan := forwardConstruction(fn, trees); plan != nil {
					trees[fn] = plan
					markTemplate(pkg, fn)
				}
			}
		})
	}
	// Only the original typed body is exported. Unexpanded uses of
	// any of these declarations are errors in verifyTemplates.
	if len(trees) != 0 || len(initializers) != 0 {
		pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool {
			if trees[fn] == nil && initializers[fn] == nil {
				return false
			}
			fn.Body = nil
			return true
		})
	}
	return trees, initializers
}

func forwardConstruction(fn *ir.Func, trees map[*ir.Func]*construction) *construction {
	if len(fn.Body) != 1 || !concreteBody(fn) || fn.Sym().Linkname != "" || fn.Pragma&^ir.Noinline != 0 || ir.IsIntrinsicSym(fn.Sym()) {
		return nil
	}
	ret, ok := fn.Body[0].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 {
		return nil
	}
	target := directTarget(ret.Results[0])
	plan := trees[target]
	if plan == nil || target.Type().HasShape() || chainParam(target) >= 0 {
		return nil
	}
	link, ok := constructorParams(fn)
	if !ok || link >= 0 || !types.IdenticalStrict(fn.Type().Result(0).Type, target.Type().Result(0).Type) {
		return nil
	}
	call := directRecordCall(ret.Results[0], target)
	if call == nil {
		return nil
	}
	slots := make(map[ir.Node]int)
	for i, f := range fn.Type().Params() {
		if x, ok := f.Nname.(*ir.Name); ok {
			slots[x] = i
		}
	}
	for _, arg := range call.Args {
		if !constructorOperand(fn, arg) {
			return nil
		}
	}
	next := *plan
	next.inputs = make(map[*ir.Name]constructionInput, len(plan.inputs))
	for name, input := range plan.inputs {
		if input.literal == nil {
			arg := call.Args[input.slot]
			if index, ok := slots[arg]; ok {
				input.slot = index
			} else if arg.Op() == ir.OLITERAL {
				input.literal = arg
			} else {
				return nil
			}
		}
		next.inputs[name] = input
	}
	return &next
}

func constructorOperand(fn *ir.Func, arg ir.Node) bool {
	if len(arg.Init()) != 0 {
		return false
	}
	if arg.Op() == ir.OLITERAL {
		return scalar(arg.Type())
	}
	x, ok := arg.(*ir.Name)
	return ok && x.Class == ir.PPARAM && x.Curfn == fn && !x.Addrtaken() && !x.IsClosureVar()
}

// The only potentially skipped work is an unsuccessful comma-ok type
// assertion and its short-circuited branch. A consumer must prove that
// the actual dynamic type cannot enter that branch.
func (p *construction) prepare(methods map[*ir.Func]*recordInit) bool {
	fn := p.origin
	if !concreteBody(fn) || len(fn.Body) < 2 || !initializedRecordSignature(fn) || !interfaceInputs(fn.Type()) {
		return false
	}
	body := fn.Body
	if as, ok := body[0].(*ir.AssignListStmt); ok && as.Op() == ir.OAS2 && len(as.Rhs) == 2 && guardPair(fn, as, false) {
		test := guardedAssertion(fn, as)
		branch, ok := body[1].(*ir.IfStmt)
		if !ok || test == nil || !types.IdenticalStrict(test.Type(), fn.Type().Result(0).Type) || test.X.Op() != ir.ONAME || !constructorOperand(fn, test.X) ||
			len(branch.Init()) != 0 || len(branch.Else) != 0 || len(branch.Body) != 1 {
			return false
		}
		cond := branch.Cond
		if e, ok := cond.(*ir.LogicalExpr); ok && e.Op() == ir.OANDAND && len(e.Init()) == 0 {
			p.condition = e.Y
			cond = e.X
		}
		ret, ok := branch.Body[0].(*ir.ReturnStmt)
		if cond != as.Lhs[1] || !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 || ret.Results[0] != as.Lhs[0] {
			return false
		}
		p.guard = test.X.(*ir.Name)
		p.asserted = as.Lhs[0].(*ir.Name)
		body = body[2:]
	}
	// Preserve scalar decisions as assignments to fresh local slots.
	// The literal can never see the caller's mutable bindings directly.
	v := recordVerifier{fn: fn}
	for _, f := range fn.Type().Params() {
		if x, ok := f.Nname.(*ir.Name); ok && scalar(f.Type) && !x.Addrtaken() && !x.IsClosureVar() {
			v.locals.Add(x)
		}
	}
	for len(body) > 1 {
		branch, ok := body[0].(*ir.IfStmt)
		if !ok {
			break
		}
		if len(branch.Init()) != 0 || len(branch.Else) != 0 || len(branch.Body) != 1 || !v.condition(branch.Cond) {
			return false
		}
		as, ok := branch.Body[0].(*ir.AssignStmt)
		if !ok || as.Def || len(as.Init()) != 0 || !v.destination(as.X) || !v.value(as.Y, as.X.Type()) {
			return false
		}
		p.setup.Append(branch)
		body = body[1:]
	}
	if len(body) == 0 {
		return false
	}
	ret, ok := body[len(body)-1].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 {
		return false
	}
	var addr *ir.AddrExpr
	switch len(body) {
	case 1:
		addr, _ = ret.Results[0].(*ir.AddrExpr)
	case 3:
		addr = initializedObject(fn, body, ret.Results[0], methods)
	}
	if addr == nil || addr.Op() != ir.OPTRLIT || !types.IdenticalStrict(addr.Type(), fn.Type().Result(0).Type) {
		return false
	}
	p.literal = checkedTree(fn, addr)
	return p.literal != nil
}

func validDimension(n ir.Node, valid func(ir.Node) bool) bool {
	call, ok := n.(*ir.CallExpr)
	if !ok || len(call.Init()) != 0 || call.Fun != nil || call.Type() != types.Types[types.TINT] || call.RType != nil ||
		call.GoDefer || call.DeferAt != nil || len(call.KeepAlive) != 0 || call.IsDDD || len(call.Args) == 0 {
		return false
	}
	for _, arg := range call.Args {
		if arg.Type() != call.Type() || (arg.Op() != ir.ONAME && arg.Op() != ir.OLITERAL) || !valid(arg) {
			return false
		}
	}
	return true
}

func (b *treeBinder) save(value ir.Node) *ir.Name {
	as := ir.NewAssignStmt(b.call.Pos(), nil, value)
	x := bindOwnerSlot(b.fn, as, value.Type())
	b.init.Append(typecheck.Stmt(as))
	return x
}

func (p *construction) instantiate(fn *ir.Func, call *ir.CallExpr, args ir.Nodes, init *ir.Nodes) ir.Node {
	b := treeBinder{fn: fn, target: p.origin, call: call, init: init, values: make(map[*ir.Name]ir.Node)}
	for x, input := range p.inputs {
		if lit := input.literal; lit != nil {
			b.values[x] = ir.NewBasicLit(call.Pos(), lit.Type(), lit.Val())
			continue
		}
		b.values[x] = args[input.slot]
		if scalar(x.Type()) && (p.guard != nil || len(p.setup) > 0) {
			value := ir.StaticValue(call.Args[input.slot])
			if value.Op() == ir.OLITERAL && len(value.Init()) == 0 && types.IdenticalStrict(value.Type(), x.Type()) {
				b.values[x] = ir.NewBasicLit(call.Pos(), x.Type(), value.Val())
			}
		}
	}
	// A forwarding call can pass a constant or pass one value twice.
	// A write to a formal changes neither the constant nor its siblings.
	for _, stmt := range p.setup {
		branch := stmt.(*ir.IfStmt)
		dst := branch.Body[0].(*ir.AssignStmt).X.(*ir.Name)
		if take, ok := b.constantTest(branch.Cond); ok {
			if !take {
				continue
			}
			if actual := b.constant(branch.Body[0].(*ir.AssignStmt).Y); actual != nil {
				b.values[dst] = actual
				continue
			}
		}
		b.values[dst] = b.save(b.values[dst])
		var copyExpr func(ir.Node) ir.Node
		copyExpr = func(n ir.Node) ir.Node {
			if x, ok := n.(*ir.Name); ok {
				if value := b.values[x]; value != nil {
					return value
				}
				// A condition can refer to a package error sentinel.
				// Its identity must survive parameter substitution.
				return x
			}
			v := ir.Copy(n)
			ir.EditChildren(v, copyExpr)
			return v
		}
		init.Append(copyExpr(stmt))
	}
	return b.bind(p.literal, call.Type())
}

// Only the dynamic type is needed here. Leave the whole conversion
// (including a constructor call or a typed nil) in the saved argument.
// The ordinary interface proof checks the payload after factory lowering.
func disjointReceiver(n ir.Node, result *types.Type) bool {
	n = ir.StaticValue(n)
	if v := singletonValue(n); v != nil {
		return !types.Identical(v.Type(), result)
	}
	c, ok := n.(*ir.ConvExpr)
	return ok && c.Op() == ir.OCONVIFACE && !c.X.Type().IsInterface() && !c.X.Type().HasShape() && !types.Identical(c.X.Type(), result)
}

func (b *treeBinder) constant(n ir.Node) ir.Node {
	if x, ok := n.(*ir.Name); ok {
		n = b.values[x]
	}
	if n != nil && n.Op() == ir.OLITERAL && n.Type().IsInteger() {
		return n
	}
	return nil
}

// Resolve comparisons only over exact integer constants. For unknown
// inputs keep the original branch in the caller's control flow.
func (b *treeBinder) constantTest(cond ir.Node) (bool, bool) {
	cmp, ok := cond.(*ir.BinaryExpr)
	if !ok {
		return false, false
	}
	x, y := b.constant(cmp.X), b.constant(cmp.Y)
	if x == nil || y == nil {
		return false, false
	}
	return compareConstants(cmp.Op(), x, y)
}
func compareConstants(op ir.Op, x, y ir.Node) (bool, bool) {
	switch op {
	case ir.OEQ:
		return constant.Compare(x.Val(), token.EQL, y.Val()), true
	case ir.ONE:
		return constant.Compare(x.Val(), token.NEQ, y.Val()), true
	case ir.OLT:
		return constant.Compare(x.Val(), token.LSS, y.Val()), true
	case ir.OLE:
		return constant.Compare(x.Val(), token.LEQ, y.Val()), true
	case ir.OGT:
		return constant.Compare(x.Val(), token.GTR, y.Val()), true
	case ir.OGE:
		return constant.Compare(x.Val(), token.GEQ, y.Val()), true
	}
	return false, false
}
