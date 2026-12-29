// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package walk

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Owner mode of order
//
// Package lifetime decides after which statement an object can be released.
// For that it has to see every reference that a function holds between two
// statements in a variable, and an assignment that overwrites one has to be a
// statement of its own. order gives nearly that. In owner mode it adds:
//
//   - A parallel assignment, also one to the results in a return statement,
//     becomes single assignments. Walk would do that with the same function.
//   - An allocation inside an expression moves into a temporary directly
//     before the statement. All calls are in statements before that, so this
//     only changes which of several run-time panics comes first where the
//     language leaves that open.
//   - A result of a call, or a received value, that nobody uses is kept in a
//     temporary.
//   - The tag of a switch statement is a temporary.
//   - The variables of a range statement get their values from temporaries, in
//     an assignment at the start of the body.
//   - A condition with temporaries that have pointers becomes a bool, so that
//     the temporaries do not outlive its evaluation.
//   - A temporary with pointers is cleared after its last use, where control
//     goes on.
//
// Forms that walk recognizes and lowers without the allocation stay as they
// are: see hoistIn and allocates.

// keepResult reports whether a result of type t that nobody uses needs a
// temporary.
func (o *orderState) keepResult(t *types.Type) bool {
	return o.owner && t.HasPointers()
}

// keepResults adds the call statement n, with temporaries for its results.
func (o *orderState) keepResults(n *ir.CallExpr) {
	results := n.Fun.Type().Results()
	lhs := make([]ir.Node, len(results))
	keep := false
	for i, r := range results {
		lhs[i] = ir.BlankNode
		if o.keepResult(r.Type) {
			keep = true
			lhs[i] = o.newTemp(r.Type, true)
		}
	}
	switch {
	case !keep:
		o.add(n)
	case len(results) == 1:
		o.append(ir.NewAssignStmt(n.Pos(), lhs[0], n))
	default:
		as := ir.NewAssignListStmt(n.Pos(), ir.OAS2FUNC, lhs, []ir.Node{n})
		as.SetTypecheck(1)
		o.add(as)
	}
}

// clearTemp clears the temporaries with pointers above mark.
func (o *orderState) clearTemp(mark ordermarker) {
	for _, n := range o.temp[mark:] {
		if n.Type().HasPointers() {
			o.append(ir.NewAssignStmt(base.Pos, n, nil))
		}
	}
}

// assignList adds the assignments of n, whose operands are ordered.
func (o *orderState) assignList(n *ir.AssignListStmt) {
	if !o.owner {
		o.add(n)
		return
	}
	for _, as := range ascompatee(ir.OAS, n.Lhs, n.Rhs, o) {
		o.append(as)
	}
}

// assignResults adds the assignments to the result variables that are part of
// n, and takes them from n.
func (o *orderState) assignResults(n *ir.ReturnStmt) {
	for _, as := range assignResults(n, o) {
		o.append(as)
	}
	n.Results = nil
}

// cond orders the condition of an OFOR or OIF statement in place.
func (o *orderState) cond(n ir.Node) ir.Node {
	if !o.owner || n == nil {
		return o.exprInPlace(n)
	}
	order := orderState{free: o.free, owner: true}
	n = order.hoistExpr(order.expr(n, nil))
	for _, t := range order.temp {
		if t.Type().HasPointers() {
			b := o.newTemp(n.Type(), false)
			order.append(ir.NewAssignStmt(base.Pos, b, n))
			order.popTemp(0)
			n = b
			break
		}
	}
	o.temp = append(o.temp, order.temp...)
	return ir.InitExpr(order.out, n)
}

// switchTag copies the tag of n, whose operands are ordered, since a call in
// a case may change the variable. Walk makes such a copy, too.
func (o *orderState) switchTag(n *ir.SwitchStmt) {
	tag := &n.Tag
	if guard, ok := n.Tag.(*ir.TypeSwitchGuard); ok {
		tag = &guard.X
	}
	switch x := *tag; {
	case x == nil || !x.Type().HasPointers() || x.Op() == ir.OLITERAL || ir.IsAutoTmp(x):
	case x.Op() == ir.OBYTES2STR && allCaseExprsAreSideEffectFree(n):
		// Walk does the same, but would find a temporary here.
		x.(*ir.ConvExpr).SetOp(ir.OBYTES2STRTMP)
	default:
		*tag = o.copyExpr(x)
	}
}

// rangeVars makes the assignment to the variables of n a statement of its
// body, unless it cannot overwrite a pointer.
func (o *orderState) rangeVars(n *ir.RangeStmt) {
	isBlankOrNil := func(v ir.Node) bool { return v == nil || ir.IsBlank(v) }
	simple := func(v ir.Node) bool {
		return isBlankOrNil(v) || v.Op() == ir.ONAME && !v.Type().HasPointers()
	}
	if simple(n.Key) && simple(n.Value) {
		return
	}

	key, value := types.Types[types.TINT], (*types.Type)(nil)
	switch t := typecheck.RangeExprType(n.X.Type()); t.Kind() {
	default:
		key = t // integer
	case types.TARRAY, types.TSLICE:
		value = t.Elem()
	case types.TSTRING:
		value = types.RuneType
	case types.TMAP:
		key, value = t.Key(), t.Elem()
	case types.TCHAN:
		key = t.Elem()
	}

	// The conversions to the types of the variables are part of this
	// assignment, too.
	var as ir.Node
	k, v := n.Key, n.Value
	if !ir.IsBlank(k) {
		k = o.newTemp(key, false)
	}
	if !isBlankOrNil(v) {
		v = o.newTemp(value, false)
	}
	switch {
	case isBlankOrNil(v):
		as = rangeAssign(n, k)
	case ir.IsBlank(k): // it cannot be on the right side
		as = ir.NewAssignStmt(n.Pos(), n.Value, rangeConvert(n, n.Value.Type(), v, n.ValueTypeWord, n.ValueSrcRType))
	default:
		as = rangeAssign2(n, k, v)
	}
	n.Body.Prepend(typecheck.Stmt(as))
	n.Key, n.Value = k, v
	n.KeyTypeWord, n.KeySrcRType = nil, nil
	n.ValueTypeWord, n.ValueSrcRType = nil, nil
}

// hoist moves the allocations inside the ordered statement n into
// temporaries. An allocation whose result is assigned to a variable as it is
// stays. So do those in conditions and in the cases of a switch statement,
// which have been hoisted already to the place where they are evaluated.
func (o *orderState) hoist(n ir.Node) {
	switch n.Op() {
	case ir.OAS:
		n := n.(*ir.AssignStmt)
		o.hoistIn(n.X)
		if n.Y == nil {
			break
		}
		if n.X.Op() == ir.ONAME && !ir.IsBlank(n.X) {
			o.hoistIn(n.Y)
		} else {
			n.Y = o.hoistExpr(n.Y)
		}

	case ir.OASOP:
		n := n.(*ir.AssignOpStmt)
		o.hoistIn(n.X)
		n.Y = o.hoistExpr(n.Y)

	case ir.OAS2FUNC, ir.OAS2RECV, ir.OAS2MAPR, ir.OAS2DOTTYPE:
		// The variables are temporaries, see as2func and as2ok.
		o.hoistIn(n.(*ir.AssignListStmt).Rhs[0])

	case ir.OCALLFUNC, ir.OCALLINTER, ir.OCHECKNIL, ir.OCLEAR, ir.OCLOSE, ir.OPANIC, ir.ORECV,
		ir.OCOPY, ir.OPRINT, ir.OPRINTLN, ir.ORECOVER, ir.ODELETE, ir.OSEND:
		o.hoistIn(n)

	case ir.ODEFER, ir.OGO:
		// Not hoistIn(call): there is no direct call of a closure here.
		n := n.(*ir.GoDeferStmt)
		call := n.Call.(*ir.CallExpr)
		// The temporary for the closure is not used again, and the body of a
		// closure cannot name the closure itself.
		n.Owned = n.Op() == ir.OGO && call.Fun.Op() == ir.OCLOSURE && allocates(call.Fun)
		call.Fun = o.hoistExpr(call.Fun)

	case ir.ORANGE:
		n := n.(*ir.RangeStmt)
		n.X = o.hoistExpr(n.X)

	case ir.OSWITCH:
		n := n.(*ir.SwitchStmt)
		if n.Tag != nil && n.Tag.Op() != ir.OTYPESW {
			n.Tag = o.hoistExpr(n.Tag)
		}
	}
}

// hoistExpr returns n without allocations.
func (o *orderState) hoistExpr(n ir.Node) ir.Node {
	o.hoistIn(n)
	if allocates(n) {
		return o.copyExpr(n)
	}
	return n
}

// hoistIn moves the allocations of the operands of n into temporaries, except
// for the operands that walk does not evaluate as such.
func (o *orderState) hoistIn(n ir.Node) {
	switch n.Op() {
	case ir.OLEN:
		if isByteCount(n) {
			n = n.(*ir.UnaryExpr).X // len(string(b)) is len(b)
		}
	case ir.OSTR2BYTES:
		if x := n.(*ir.ConvExpr).X; x.Op() == ir.OADDSTR {
			n = x // []byte(a + b) is a single allocation
		}
	case ir.OCALLFUNC:
		if n := n.(*ir.CallExpr); n.Fun.Op() == ir.OCLOSURE {
			// See directClosureCall.
			for i, arg := range n.Args {
				n.Args[i] = o.hoistExpr(arg)
			}
			return
		}
	}
	ir.EditChildren(n, o.hoistExpr)
}

// allocates reports whether walk lowers the ordered expression n itself, not
// its operands, to code that may allocate storage. It does not know the
// operations that order never leaves inside an expression.
func allocates(n ir.Node) bool {
	switch n.Op() {
	case ir.OADDSTR, ir.OBYTES2STR, ir.ORUNES2STR:
		// A buffer in the frame only serves for short strings.
		return true

	case ir.OMAPLIT:
		// Even if the map is in the frame, its tables may not be.
		return true

	case ir.OPTRLIT, ir.OSLICELIT, ir.OMETHVALUE, ir.ORUNESTR:
		return n.Esc() != ir.EscNone

	case ir.OCLOSURE:
		return n.Esc() != ir.EscNone && n.(*ir.ClosureExpr).Func.IsClosure()

	case ir.OCONVIFACE:
		return DataWordAllocates(n.(*ir.ConvExpr))
	}
	return false
}

// DataWordAllocates reports whether dataWord calls the runtime for the ordered
// conversion conv.
func DataWordAllocates(conv *ir.ConvExpr) bool {
	from := conv.X.Type()
	if from.IsInterface() || types.IsDirectIface(from) || from.Size() == 0 {
		return false
	}
	if from.Size() == 1 {
		sc := from.SoleComponent()
		if sc == nil {
			sc = from
		}
		if sc.IsInteger() || sc.IsBoolean() {
			return false
		}
	}
	switch x := conv.X.(type) {
	case *ir.LinksymOffsetExpr:
		if x.Linksym == ir.Syms.ZeroVal {
			return false
		}
	case *ir.Name:
		if x.Class == ir.PEXTERN && x.Readonly() {
			return false
		}
	}
	return conv.Esc() != ir.EscNone || from.Size() > 1024
}
