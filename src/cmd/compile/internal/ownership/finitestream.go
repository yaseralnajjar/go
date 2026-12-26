// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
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
	return literalReadSource(value, buf) != nil
}

func literalReadSource(value ir.Node, buf *ir.Name) ir.Node {
	op, ok := value.(*ir.BinaryExpr)
	if !ok || op.Op() != ir.OCOPY || op.X != buf || len(value.Init()) != 0 {
		return nil
	}
	src := op.Y
	for src.Op() == ir.OCONVNOP && len(src.Init()) == 0 {
		src = src.(*ir.ConvExpr).X
	}
	if len(src.Init()) != 0 || !ir.IsConst(src, constant.String) {
		return nil
	}
	return src
}

// progressReader is independent of end-of-stream. A method returning
// one byte forever can fill a bounded destination but cannot finish Copy.
// readCountBound has already excluded named result writes and defers.
func progressReader(fn *ir.Func) bool {
	buf, _ := fn.Type().Param(0).Nname.(*ir.Name)
	if buf == nil || !concreteDeclaration(fn) {
		return false
	}
	return !ir.Any(fn, func(n ir.Node) bool {
		ret, ok := n.(*ir.ReturnStmt)
		if !ok {
			return false
		}
		if len(ret.Results) != 2 {
			return true
		}
		if _, terminal := sentinelName(ret.Results[1]); terminal {
			return false
		}
		v := ret.Results[0]
		if integerLiteral(v, 1) || currentLength(v, buf) {
			return false
		}
		src := literalReadSource(v, buf)
		return (src == nil || ir.StringVal(src) == "") && !positiveSuffixCopy(fn, buf, ret)
	})
}

// positiveSuffixCopy proves that copy(buf, s[i:]) returns a positive
// count for nonempty buf. The fallthrough edge of an earlier guard must
// establish i < len(s). Require immutable operands and the same count
// binding. The ordinary bounds checks independently establish i >= 0.
func positiveSuffixCopy(fn *ir.Func, buf *ir.Name, ret *ir.ReturnStmt) bool {
	local := func(n ir.Node) *ir.Name {
		x, ok := n.(*ir.Name)
		if !ok || x.Class != ir.PAUTO || x.Curfn != fn || x.IsClosureVar() || x.Addrtaken() || ir.Reassigned(x) {
			return nil
		}
		return x
	}
	count := local(ret.Results[0])
	if count == nil {
		return false
	}
	def, ok := count.Defn.(*ir.AssignStmt)
	if !ok || !def.Def || def.X != count {
		return false
	}
	cp, ok := def.Y.(*ir.BinaryExpr)
	if !ok || cp.Op() != ir.OCOPY || cp.X != buf || len(cp.Init()) != 0 {
		return false
	}
	tail, ok := cp.Y.(*ir.SliceExpr)
	if !ok || tail.Op() != ir.OSLICESTR && tail.Op() != ir.OSLICE || tail.High != nil || tail.Max != nil || len(tail.Init()) != 0 {
		return false
	}
	s, i := local(tail.X), local(tail.Low)
	if s == nil || i == nil || !(s.Type().IsString() || view(s.Type())) || !i.Type().IsInteger() {
		return false
	}
	// No jump may bypass the guard or the definition.
	if ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OGOTO }) {
		return false
	}
	guarded, copied := false, false
	for _, stmt := range fn.Body {
		switch stmt {
		case def:
			copied = guarded
		case ret:
			return copied
		}
		g, ok := stmt.(*ir.IfStmt)
		if !ok || len(g.Else) != 0 || len(g.Body) != 1 || g.Body[0].Op() != ir.ORETURN {
			continue
		}
		edgeComparisons(g.Cond, false, func(cmp *ir.BinaryExpr, truth bool) {
			if !truth && cmp.Op() == ir.OGE && cmp.X == i && currentLength(cmp.Y, s) {
				guarded = true
			}
		})
	}
	return false
}

// Keep the original call and all three results together after the
// error has been lowered to text and a tag.
func checkedRead(fn *ir.Func, as *ir.AssignListStmt) (*ir.CallExpr, ir.OwnershipSummary) {
	if as.Op() != ir.OAS2 || len(as.Lhs) != 3 || len(as.Rhs) != 3 {
		return nil, ir.OwnershipSummary{}
	}
	inner := resultCallInit(as.Rhs[0])
	if inner == nil || !inner.Def || len(inner.Rhs) != 1 {
		return nil, ir.OwnershipSummary{}
	}
	call, ok := inner.Rhs[0].(*ir.CallExpr)
	if !ok || !directErrorCall(call) || len(call.Args) != 2 || len(inner.Lhs) != 3 {
		return nil, ir.OwnershipSummary{}
	}
	// Dead-store elimination can replace an unused error message
	// with "_ = 0". Check the original result slot in that case.
	// The tag controlling the backedge must still be the exact result.
	values := as.Rhs
	if ir.IsBlank(as.Lhs[1]) && integerLiteral(values[1], 0) {
		values = ir.Nodes{values[0], inner.Lhs[1], values[2]}
	}
	if !verifiedResultTemps(fn, call.Fun.Type(), inner, values) {
		return nil, ir.OwnershipSummary{}
	}
	fact := typecheck.Target.OwnershipSummaries[errorTarget(call)]
	if !fact.ErrorResult || !fact.BoundedRead {
		return nil, ir.OwnershipSummary{}
	}
	return call, fact
}

// boundedReadLoop runs on the final checked IR. Every path back to
// the header must perform one read on the same receiver and can do
// so only after testing that read's error tag.
func boundedReadLoop(fn *ir.Func, loop *ir.ForStmt) bool {
	if loop.Cond != nil {
		return boundedFillLoop(fn, loop)
	}
	_, body := progressCode(fn, loop)
	if loop.Post != nil || len(loop.Init()) != 0 || len(body) < 2 {
		return false
	}
	as, ok := body[0].(*ir.AssignListStmt)
	if !ok || !as.Def {
		return false
	}
	call, fact := checkedRead(fn, as)
	if !fact.FiniteRead || !exclusiveReader(fn, call, as, as.Lhs[2]) {
		return false
	}
	tag, ok := as.Lhs[2].(*ir.Name)
	if !ok || tag.Curfn != fn || tag.Class != ir.PAUTO || tag.Addrtaken() || tag.IsClosureVar() {
		return false
	}
	guard, ok := body[len(body)-1].(*ir.IfStmt)
	if !ok || len(guard.Init()) != 0 || len(guard.Else) != 0 || len(guard.Body) == 0 || guard.Body[len(guard.Body)-1].Op() != ir.ORETURN {
		return false
	}
	return readTagTest(guard.Cond, tag, ir.ONE)
}

func readTagTest(cond ir.Node, tag *ir.Name, op ir.Op) bool {
	if c, ok := cond.(*ir.ConvExpr); ok && c.Op() == ir.OCONVNOP && len(c.Init()) == 0 {
		cond = c.X
	}
	test, ok := cond.(*ir.BinaryExpr)
	return ok && test.Op() == op && len(test.Init()) == 0 && test.X == tag &&
		ir.IsConst(test.Y, constant.String) && ir.StringVal(test.Y) == "" && len(test.Y.Init()) == 0
}

func exclusiveReader(fn *ir.Func, call *ir.CallExpr, as *ir.AssignListStmt, tag ir.Node) bool {
	src, ok := call.Args[0].(*ir.Name)
	if !ok || src.Curfn != fn || src.Class != ir.PPARAM || src.Addrtaken() || src.IsClosureVar() {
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
		if v.Op() == ir.OCLOSURE || v.Op() == ir.OGOTO || v.Op() == ir.OCONTINUE || tag != nil && v != as && writesIndex(v, tag, nil) {
			return true
		}
		return ir.DoChildrenWithHidden(v, invalid)
	}
	return !invalid(fn) && uses == 1
}

// boundedFillLoop checks the lowered ReadAtLeast loop. The count cannot
// wrap because Read receives only the nonempty suffix. A successful
// call must advance n or consume one step of a finite reader.
func boundedFillLoop(fn *ir.Func, loop *ir.ForStmt) bool {
	entry, body := progressCode(fn, loop)
	if len(body) != 3 || loop.Cond == nil || len(loop.Cond.Init()) != 0 {
		return false
	}
	cond, ok := loop.Cond.(*ir.LogicalExpr)
	if !ok || cond.Op() != ir.OANDAND {
		return false
	}
	window, n, buf := readWindow(fn, entry)
	if window != loop {
		return false
	}
	zero, ok := body[0].(*ir.AssignStmt)
	if !ok || zero.Y != nil || len(zero.Init()) != 1 {
		return false
	}
	decl, ok := zero.Init()[0].(*ir.Decl)
	if !ok || decl.X != zero.X || len(decl.Init()) != 0 {
		return false
	}
	as, ok := body[1].(*ir.AssignListStmt)
	if !ok || len(as.Init()) != 0 {
		return false
	}
	call, fact := checkedRead(fn, as)
	if call == nil || !fact.ProgressRead && !fact.FiniteRead {
		return false
	}
	count, ok := as.Lhs[0].(*ir.Name)
	if !ok || count != zero.X || count.Class != ir.PAUTO || count.Curfn != fn || count.Addrtaken() {
		return false
	}
	tag, ok := as.Lhs[2].(*ir.Name)
	if !ok || tag.Curfn != fn || tag.Class != ir.PPARAMOUT || tag.Addrtaken() || !readTagTest(cond.Y, tag, ir.OEQ) {
		return false
	}
	add, ok := body[2].(*ir.AssignOpStmt)
	if !ok || add.X != n || add.AsOp != ir.OADD || add.Y != count || len(add.Init()) != 0 {
		return false
	}
	tail, ok := call.Args[1].(*ir.SliceExpr)
	if !ok || tail.Op() != ir.OSLICE || tail.X != buf || tail.Low != n || tail.High != nil || tail.Max != nil || len(tail.Init()) != 0 || !tail.Bounded() {
		return false
	}
	// The tag may change after the loop. There are no intervening
	// statements between its assignment and the next condition.
	return fact.ProgressRead || exclusiveReader(fn, call, as, nil)
}
