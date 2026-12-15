// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"go/constant"
)

// finiteReader refines a bounded count with a separate termination
// proof. The receiver must be held exclusively between calls. Merely
// returning a positive count does not prove that a stream ends.
func finiteReader(fn *ir.Func) bool {
	terminal := func(n ir.Node) bool {
		ret, ok := n.(*ir.ReturnStmt)
		if !ok || len(ret.Results) != 2 || len(ret.Init()) != 0 {
			return false
		}
		_, ok = sentinelName(ret.Results[1])
		return ok
	}
	if len(fn.Body) == 1 {
		return terminal(fn.Body[0])
	}
	if len(fn.Body) != 3 {
		return false
	}
	guard, ok := fn.Body[0].(*ir.IfStmt)
	if !ok || len(guard.Init()) != 0 || len(guard.Else) != 0 || len(guard.Body) != 1 || !terminal(guard.Body[0]) {
		return false
	}
	test, ok := guard.Cond.(*ir.BinaryExpr)
	if !ok || (test.Op() != ir.OEQ && test.Op() != ir.OLE) || len(test.Init()) != 0 || !integerLiteral(test.Y, 0) {
		return false
	}
	step, ok := fn.Body[1].(*ir.AssignOpStmt)
	if !ok || step.AsOp != ir.OSUB || !integerLiteral(step.Y, 1) || len(step.Init()) != 0 {
		return false
	}
	// Equality with zero also suffices for a signed fixed-width
	// counter. Go subtraction wraps, so repeated decrement reaches
	// zero in at most 2^width - 1 steps.
	left, ok := test.X.(*ir.SelectorExpr)
	dst, assigned := step.X.(*ir.SelectorExpr)
	if !ok || !assigned || left.Op() != ir.ODOTPTR || dst.Op() != ir.ODOTPTR || left.X != fn.Type().Recv().Nname || dst.X != left.X || left.Selection == nil || left.Selection != dst.Selection ||
		!left.Type().IsInteger() || len(left.Init()) != 0 || len(dst.Init()) != 0 {
		return false
	}
	ret, ok := fn.Body[2].(*ir.ReturnStmt)
	if !ok || len(ret.Results) != 2 || len(ret.Init()) != 0 || !ir.IsNil(ret.Results[1]) || len(ret.Results[1].Init()) != 0 {
		return false
	}
	// No call, alias or intermediate write can restore the counter.
	// Restrict the successful return to a pure count or a literal copy.
	value := ret.Results[0]
	if len(value.Init()) != 0 {
		return false
	}
	buf, _ := fn.Type().Param(0).Nname.(*ir.Name)
	if buf == nil {
		return false
	}
	if value.Op() != ir.OCOPY {
		return integerLiteral(value, 0) || integerLiteral(value, 1) || currentLength(value, buf)
	}
	op := value.(*ir.BinaryExpr)
	src := op.Y
	for src.Op() == ir.OCONVNOP && len(src.Init()) == 0 {
		src = src.(*ir.ConvExpr).X
	}
	return op.X == buf && len(src.Init()) == 0 && ir.IsConst(src, constant.String)
}

// boundedReadLoop runs on the final checked IR. Every path back to
// the header must perform one read on the same receiver and can do
// so only after testing that read's error tag.
func boundedReadLoop(fn *ir.Func, loop *ir.ForStmt) bool {
	if loop.Cond != nil || loop.Post != nil || len(loop.Init()) != 0 || len(loop.Body) < 2 {
		return false
	}
	as, ok := loop.Body[0].(*ir.AssignListStmt)
	if !ok || !as.Def || as.Op() != ir.OAS2 || len(as.Lhs) != 3 || len(as.Rhs) != 3 {
		return false
	}
	inner := resultCallInit(as.Rhs[0])
	if inner == nil || !inner.Def || len(inner.Rhs) != 1 {
		return false
	}
	call, ok := inner.Rhs[0].(*ir.CallExpr)
	if !ok || !directErrorCall(call) || len(call.Args) != 2 || len(inner.Lhs) != 3 {
		return false
	}
	// Dead-store elimination can replace an unused error message
	// with "_ = 0". Check the original result slot in that case.
	// The tag controlling the backedge must still be the exact result.
	values := as.Rhs
	if ir.IsBlank(as.Lhs[1]) && integerLiteral(values[1], 0) {
		values = ir.Nodes{values[0], inner.Lhs[1], values[2]}
	}
	if !verifiedResultTemps(fn, call.Fun.Type(), inner, values) {
		return false
	}
	fact := typecheck.Target.OwnershipSummaries[errorTarget(call)]
	if !fact.ErrorResult || !fact.BoundedRead || !fact.FiniteRead {
		return false
	}
	src, ok := call.Args[0].(*ir.Name)
	if !ok || src.Curfn != fn || src.Class != ir.PPARAM || src.Addrtaken() || src.IsClosureVar() {
		return false
	}
	tag, ok := as.Lhs[2].(*ir.Name)
	if !ok || tag.Curfn != fn || tag.Class != ir.PAUTO || tag.Addrtaken() || tag.IsClosureVar() {
		return false
	}
	guard, ok := loop.Body[len(loop.Body)-1].(*ir.IfStmt)
	if !ok || len(guard.Init()) != 0 || len(guard.Else) != 0 || len(guard.Body) == 0 || guard.Body[len(guard.Body)-1].Op() != ir.ORETURN {
		return false
	}
	cond := guard.Cond
	if c, ok := cond.(*ir.ConvExpr); ok && c.Op() == ir.OCONVNOP && len(c.Init()) == 0 {
		cond = c.X
	}
	test, ok := cond.(*ir.BinaryExpr)
	if !ok || test.Op() != ir.ONE || len(test.Init()) != 0 || test.X != tag || !ir.IsConst(test.Y, constant.String) || ir.StringVal(test.Y) != "" || len(test.Y.Init()) != 0 {
		return false
	}
	// Exclusive argument checking rules out a second mutable path
	// through the writer or buffer. Do not allow even a local alias
	// of the receiver, a skipped error check, or a substituted tag.
	uses := 0
	var invalid func(ir.Node) bool
	invalid = func(v ir.Node) bool {
		if v == src {
			uses++
		}
		if v.Op() == ir.OCLOSURE || v.Op() == ir.OGOTO || v.Op() == ir.OCONTINUE || v != as && writesIndex(v, tag, nil) {
			return true
		}
		return ir.DoChildrenWithHidden(v, invalid)
	}
	return !invalid(fn) && uses == 1
}
