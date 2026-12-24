// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// bisection proves 0 <= lo <= hi <= len(x) at the loop header.
// Every backedge must either discard [lo, mid] or discard [mid, hi).
// A comparison need not be pure, nor must the data actually be sorted.
// Only the stability of the header and the indices matters.
func (c *checker) bisection(loop *ir.ForStmt) (lo, mid, x *ir.Name) {
	test, ok := loop.Cond.(*ir.BinaryExpr)
	if !ok {
		return nil, nil, nil
	}
	lo, start := c.endpoint(test.X)
	hi, end := c.endpoint(test.Y)
	if lo == nil || hi == nil || lo == hi || !integerLiteral(start, 0) {
		return nil, nil, nil
	}
	// In a mixed short declaration, the definition of hi could
	// simultaneously overwrite an already initialized lo (or vice versa).
	if lo.Defn != hi.Defn && (lo.Defn.Op() == ir.OAS2 || hi.Defn.Op() == ir.OAS2) {
		return nil, nil, nil
	}
	x = c.stableHeader(end)
	if x == nil {
		return nil, nil, nil
	}
	mid = c.bisectionStep(loop, lo, hi, lo.Defn)
	if mid == nil {
		return nil, nil, nil
	}
	return lo, mid, x
}

// parameterBisection checks a search over [0,n) with an integer
// parameter as its limit. A nonpositive n skips the loop. Otherwise
// each iteration strictly shrinks the interval, even if the predicate
// is inconsistent. The lower endpoint can be a named result. In that
// case its declaration alone cannot establish its initial value.
func (c *checker) parameterBisection(loop *ir.ForStmt) (lo, mid, n *ir.Name) {
	body, _ := progressCode(c.fn, loop)
	for len(body) > 0 && body[0].Op() == ir.ODCL {
		body = body[1:]
	}
	if len(body) < 2 || body[1] != loop {
		return nil, nil, nil
	}
	start, ok := body[0].(*ir.AssignListStmt)
	if !ok || start.Op() != ir.OAS2 || !start.Def || len(start.Lhs) != 2 || len(start.Rhs) != 2 || !integerLiteral(start.Rhs[0], 0) {
		return nil, nil, nil
	}
	local := func(x ir.Node) *ir.Name {
		v, ok := x.(*ir.Name)
		if !ok || v.Curfn != c.fn || v.Addrtaken() || v.IsClosureVar() || v.Type() != types.Types[types.TINT] {
			return nil
		}
		return v
	}
	lo, hi, n := local(start.Lhs[0]), local(start.Lhs[1]), local(start.Rhs[1])
	if lo == nil || hi == nil || lo == hi || n == nil || lo.Class != ir.PAUTO && lo.Class != ir.PPARAMOUT ||
		hi.Class != ir.PAUTO || hi.Defn != start || n.Class != ir.PPARAM || ir.Reassigned(n) {
		return nil, nil, nil
	}
	mid = c.bisectionStep(loop, lo, hi, start)
	if mid == nil {
		return nil, nil, nil
	}
	return lo, mid, n
}

// bisectionStep verifies the midpoint, both possible updates and
// all other writes to either endpoint, including on loop backedges.
func (c *checker) bisectionStep(loop *ir.ForStmt, lo, hi *ir.Name, start ir.Node) *ir.Name {
	test, ok := loop.Cond.(*ir.BinaryExpr)
	if !ok || test.X != lo || test.Y != hi || test.Op() != ir.OLT || len(test.Init()) != 0 || len(loop.Init()) != 0 || len(loop.Body) < 2 {
		return nil
	}
	if loop.Post != nil {
		block, ok := loop.Post.(*ir.BlockStmt)
		if !ok || len(block.List) != 0 || len(block.Init()) != 0 {
			return nil
		}
	}
	// Declarations may be attached to their assignment or stand alone.
	_, body := progressCode(c.fn, loop)
	for len(body) > 0 && body[0].Op() == ir.ODCL {
		body = body[1:]
	}
	if len(body) < 2 {
		return nil
	}
	def, ok := body[0].(*ir.AssignStmt)
	if !ok || !def.Def || !midpoint(def.Y, lo, hi) {
		return nil
	}
	mid, ok := def.X.(*ir.Name)
	if !ok || mid.Defn != def || mid.Curfn != c.fn || mid.Class != ir.PAUTO || ir.Reassigned(mid) {
		return nil
	}
	last, ok := body[len(body)-1].(*ir.IfStmt)
	if !ok {
		return nil
	}
	left, right := singleAssignment(last.Body), singleAssignment(last.Else)
	if left == nil || right == nil {
		return nil
	}
	if left.X == hi {
		left, right = right, left
	}
	if left.X != lo || right.X != hi || right.Y != mid || !unitStep(left.Y, mid, ir.OADD) {
		return nil
	}
	// Check all writes, including those between initialization and
	// entry, and after the loop where lo may be guarded by lo < len(x).
	for _, stmt := range c.fn.Body {
		if ir.Any(stmt, func(n ir.Node) bool {
			switch n.Op() {
			case ir.OCONTINUE, ir.OGOTO, ir.OCLOSURE:
				return true
			}
			return n != start && n != hi.Defn && n != left && n != right && writesIndex(n, lo, hi)
		}) {
			return nil
		}
	}
	return mid
}

func (c *checker) endpoint(v ir.Node) (*ir.Name, ir.Node) {
	x, ok := v.(*ir.Name)
	if !ok || x.Class != ir.PAUTO || x.Curfn != c.fn || x.Addrtaken() || !x.Type().IsKind(types.TINT) {
		return nil, nil
	}
	switch def := x.Defn.(type) {
	case *ir.AssignStmt:
		if def.Def && def.X == x && def.Y != nil {
			return x, def.Y
		}
	case *ir.AssignListStmt:
		if def.Def && def.Op() == ir.OAS2 && len(def.Lhs) == 2 && len(def.Rhs) == 2 {
			for k, lhs := range def.Lhs {
				if lhs == x {
					return x, def.Rhs[k]
				}
			}
		}
	}
	return nil, nil
}

// int(uint(lo+hi) >> 1) is the mathematical midpoint even when the
// signed sum wraps. The unsigned sum fits because both operands are
// nonnegative ints. For lo < hi, the result is in [lo, hi).
func midpoint(v ir.Node, lo, hi *ir.Name) bool {
	// lo + ((hi-lo) >> 1) also stays in [lo, hi). The nonnegative
	// distance fits in int, as does the sum, which is smaller than hi.
	if sum, ok := v.(*ir.BinaryExpr); ok && sum.Op() == ir.OADD && len(sum.Init()) == 0 && sum.X == lo {
		shift, ok := sum.Y.(*ir.BinaryExpr)
		if !ok || shift.Op() != ir.ORSH || len(shift.Init()) != 0 || !integerLiteral(shift.Y, 1) {
			return false
		}
		diff, ok := shift.X.(*ir.BinaryExpr)
		return ok && diff.Op() == ir.OSUB && len(diff.Init()) == 0 && diff.X == hi && diff.Y == lo
	}
	out, ok := v.(*ir.ConvExpr)
	if !ok || out.Op() != ir.OCONV || !out.Type().IsKind(types.TINT) || len(out.Init()) != 0 {
		return false
	}
	shift, ok := out.X.(*ir.BinaryExpr)
	if !ok || shift.Op() != ir.ORSH || len(shift.Init()) != 0 || !integerLiteral(shift.Y, 1) {
		return false
	}
	in, ok := shift.X.(*ir.ConvExpr)
	if !ok || in.Op() != ir.OCONV || !in.Type().IsKind(types.TUINT) || len(in.Init()) != 0 {
		return false
	}
	sum, ok := in.X.(*ir.BinaryExpr)
	return ok && sum.Op() == ir.OADD && len(sum.Init()) == 0 &&
		(sum.X == lo && sum.Y == hi || sum.X == hi && sum.Y == lo)
}

// The frontend can preserve the braces of an else arm.
func singleAssignment(body ir.Nodes) *ir.AssignStmt {
	for len(body) == 1 {
		switch n := body[0].(type) {
		case *ir.BlockStmt:
			if len(n.Init()) != 0 {
				return nil
			}
			body = n.List
		case *ir.AssignStmt:
			return n
		default:
			return nil
		}
	}
	return nil
}

// A search may return an insertion point equal to the input length.
// Only propagate its lower bound. The caller must still check the upper
// bound against the precise header it indexes. Check all exits before
// any body is rewritten and keep this evidence local to the package.
func searchResults(funcs []*ir.Func) map[*ir.Func]int {
	results := make(map[*ir.Func]int)
	for _, fn := range funcs {
		sig := fn.Type()
		if sig.Recv() != nil || sig.NumResults() == 0 || !scalarResults(sig) || len(fn.Body) == 0 || fn.Sym().Linkname != "" {
			continue
		}
		ret, ok := fn.Body[len(fn.Body)-1].(*ir.ReturnStmt)
		if !ok || len(ret.Results) != sig.NumResults() {
			continue
		}
		var candidates ir.NameSet
		for _, v := range ret.Results {
			if x, ok := v.(*ir.Name); ok && x.Type() == types.Types[types.TINT] && x.Class == ir.PAUTO {
				candidates.Add(x)
			}
		}
		if len(candidates) == 0 || ir.Any(fn, func(n ir.Node) bool {
			switch n.Op() {
			case ir.ORETURN:
				return n != ret
			case ir.ODEFER, ir.OCLOSURE, ir.ORECOVER:
				return true
			}
			return false
		}) {
			continue
		}
		c := checker{fn: fn}
		for _, stmt := range fn.Body {
			loop, ok := stmt.(*ir.ForStmt)
			if !ok {
				continue
			}
			lo, _, _ := c.bisection(loop)
			if lo == nil || !candidates.Has(lo) {
				continue
			}
			for i, v := range ret.Results {
				if v == lo {
					results[fn] = i
				}
			}
		}
	}
	return results
}

// Record the result only at an immutable binding of the matching slot.
func (c *checker) searchIndices(results map[*ir.Func]int) {
	if len(results) == 0 {
		return
	}
	writes := indexOracle(c.fn)
	for _, x := range c.fn.Dcl {
		if x.Class != ir.PAUTO || !sourceName(c.fn, x) || x.Addrtaken() || x.Type() != types.Types[types.TINT] {
			continue
		}
		call, i := assignedCallResult(x.Defn, x)
		if call == nil || call.GoDefer {
			continue
		}
		if j, ok := results[directTarget(call)]; ok && i == j && !writes().Reassigned(x) {
			c.indices = append(c.indices, indexFact{x, nil})
		}
	}
}
