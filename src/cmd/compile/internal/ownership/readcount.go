// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Count proofs attach to uses of the original header. A comparison
// gives a minimum length on one edge. A checked window also proves
// that the operation cannot expose spare capacity.
type countProofs struct {
	guards  map[*ir.BinaryExpr]*ir.Name
	windows lengthWindows
}

// Function summaries number explicit parameters. A checked method
// instead has a receiver followed by a single buffer. Only the strong
// method contract applies here, since the buffer could be empty.
func tupleCount(rhs ir.Nodes) (*ir.Name, bool) {
	call := errorTuple(rhs)
	if call == nil || directTarget(call) != nil {
		return callCount(call)
	}
	fact := typecheck.Target.OwnershipSummaries[errorTarget(call)]
	if !fact.ErrorResult || !fact.BoundedRead || !fact.CountAllLengths || len(call.Args) != 2 {
		return nil, false
	}
	buf, _ := call.Args[1].(*ir.Name)
	return buf, true
}

// Keep the count, its error and its input together until the error ABI
// is lowered. Only a checked call can introduce an origin.
func assignedCount(stmt ir.Node, x *ir.Name) (ir.Node, ir.OwnershipLength) {
	if arg, fact := lengthAssignment(stmt, x, typecheck.Target); fact != nil {
		return arg, *fact
	}
	as, ok := stmt.(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OAS2 || len(as.Lhs) != 2 || as.Lhs[0] != x || as.Lhs[1] == x {
		return nil, ir.OwnershipLength{}
	}
	p, all := tupleCount(as.Rhs)
	if p == nil {
		return nil, ir.OwnershipLength{}
	}
	return p, ir.OwnershipLength{Nonnegative: all}
}

type countSites struct {
	countProofs
	points map[ir.Node]*flowPoint
	uses   []countUse
}

type countUse struct {
	site    ir.Node
	buf     *ir.Name
	proof   *valueProof
	reverse *valueProof
}

func (c countProofs) recordUses(funcs []*ir.Func) {
	for _, fn := range funcs {
		if !ir.Any(fn, func(n ir.Node) bool {
			switch as := n.(type) {
			case *ir.AssignListStmt:
				if as.Op() == ir.OAS2 {
					buf, _ := tupleCount(as.Rhs)
					return buf != nil || lengthTuple(fn, as.Rhs) != nil
				}
			case *ir.AssignStmt:
				if as.Y != nil && as.Y.Op() == ir.OLEN {
					return true
				}
				if call, ok := as.Y.(*ir.CallExpr); ok {
					buf, _ := lengthArgument(call, typecheck.Target, 0)
					return buf != nil
				}
			}
			return false
		}) {
			continue
		}
		sites := &countSites{countProofs: c, points: make(map[ir.Node]*flowPoint)}
		ir.Visit(fn, func(n ir.Node) {
			if x, _ := countOperand(n); x != nil && x.Class == ir.PAUTO {
				sites.points[n] = nil
			}
		})
		if len(sites.points) != 0 {
			values := valueFlow{counts: sites}
			values.analyze(fn)
		}
	}
}

// An index needs a strict upper bound. A one-past endpoint needs
// the same proof so adding one cannot overflow. In either case a
// negative sentinel must be excluded on all paths to this use.
func countOperand(n ir.Node) (x *ir.Name, goal valueGoal) {
	switch v := n.(type) {
	case *ir.BinaryExpr:
		switch v.Op() {
		case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE:
			value, op, k := limitOperands(v)
			if k >= 0 {
				x, _ = value.(*ir.Name)
				goal.nonnegative = k == 0 && (op == ir.OEQ || op == ir.ONE)
			}
		}
	case *ir.IndexExpr:
		if v.Op() != ir.OINDEX || len(v.Init()) != 0 {
			return
		}
		goal.header, _ = v.X.(*ir.Name)
		if goal.header == nil || !(goal.header.Type().IsSlice() || goal.header.Type().IsString()) {
			return
		}
		if cursor := beforeCursor(v.Index); cursor != nil {
			goal.positive = true
			return cursor, goal
		}
		x, _ = v.Index.(*ir.Name)
		goal.nonnegative, goal.strict = true, true
	case *ir.SliceExpr:
		if v.Op() != ir.OSLICE && v.Op() != ir.OSLICESTR || v.Max != nil || len(v.Init()) != 0 {
			return
		}
		goal.header, _ = v.X.(*ir.Name)
		if goal.header == nil {
			return
		}
		end := v.High
		if end == nil {
			end = v.Low
		} else if v.Low != nil && !integerLiteral(v.Low, 0) {
			goal.endpoint, _ = v.Low.(*ir.Name)
			if goal.endpoint == nil || goal.endpoint.Class != ir.PAUTO || !goal.endpoint.Type().IsInteger() {
				return
			}
		}
		if add, ok := end.(*ir.BinaryExpr); ok && add.Op() == ir.OADD && len(add.Init()) == 0 && integerLiteral(add.Y, 1) {
			end = add.X
			goal.strict = true
		}
		x, _ = end.(*ir.Name)
		goal.nonnegative = true
	}
	return
}

func countOrigin(n ir.Node, x *ir.Name) *ir.Name {
	arg, _ := assignedCount(n, x)
	buf, _ := arg.(*ir.Name)
	return buf
}

func (sites *countSites) resolve(r *reachingValues) {
	r.positions = r.flow.writePositions(r.entry, func(x *ir.Name) bool {
		return x.Type() != nil && (x.Type().IsInteger() || x.Type().IsSlice() || x.Type().IsString())
	})
	r.parent = r.flow.predecessorTree(r.entry)
	fn := r.fn
	oracle := indexOracle(fn)
	for site, p := range sites.points {
		if p == nil || r.parent[p] == nil {
			continue
		}
		x, goal := countOperand(site)
		buf := goal.header
		if buf == nil {
			buf = r.candidate(p, x, countOrigin)
		}
		if buf == nil || buf.Curfn != fn || buf.IsClosureVar() || buf.Class != ir.PPARAM && buf.Class != ir.PAUTO || buf.Addrtaken() || oracle().Reassigned(buf) {
			continue
		}
		goal.header = buf
		use := countUse{site: site, buf: buf, proof: r.require(r.need(p, x, goal))}
		// For a[lo:hi], either hi advanced from lo or lo retreated
		// from hi. Each proof must establish both endpoints by itself.
		if goal.endpoint != nil && !goal.strict && x.Type() == types.Types[types.TINT] && goal.endpoint.Type() == x.Type() {
			reverse := valueGoal{header: buf, endpoint: x, descending: true, nonnegative: true}
			use.reverse = r.require(r.need(p, goal.endpoint, reverse))
		}
		sites.uses = append(sites.uses, use)
	}
	r.solve()
	for _, use := range sites.uses {
		if use.proof.failed && (use.reverse == nil || use.reverse.failed) {
			continue
		}
		switch s := use.site.(type) {
		case *ir.BinaryExpr:
			sites.guards[s] = use.buf
		case *ir.IndexExpr:
			s.SetBounded(true)
		case *ir.SliceExpr:
			sites.windows[s] = use.buf
			s.SetBounded(true)
		}
	}
}

// A nonnegative width bounded by len(p[i:]) permits i += width.
// The sum cannot overflow, even when len(p) is MaxInt. This says
// nothing about progress. A decoder can return a zero width.
func cursorStep(stmt ir.Node, x *ir.Name) *ir.Name {
	var v ir.Node
	switch as := stmt.(type) {
	case *ir.AssignOpStmt:
		if as.AsOp == ir.OADD && as.X == x {
			v = as.Y
		}
	case *ir.AssignStmt:
		if add, ok := as.Y.(*ir.BinaryExpr); ok && as.X == x && add.Op() == ir.OADD && add.X == x && len(add.Init()) == 0 {
			v = add.Y
		}
	}
	width, _ := v.(*ir.Name)
	if width == x {
		return nil
	}
	return width
}

// A reverse scan uses cursor-1 both as an index and as the next
// endpoint. Only an int subtraction of one has this transfer rule.
func beforeCursor(v ir.Node) *ir.Name {
	sub, ok := v.(*ir.BinaryExpr)
	if !ok || sub.Op() != ir.OSUB || sub.Type() != types.Types[types.TINT] || len(sub.Init()) != 0 || !integerLiteral(sub.Y, 1) {
		return nil
	}
	x, _ := sub.X.(*ir.Name)
	return x
}

func (g *valueGoal) countSource(n ir.Node, x *ir.Name) (*ir.Name, bool) {
	if g.positive {
		// The guard must apply to the value before this subtraction.
		// A previous iteration cannot establish it for a new value.
		y := copiedName(n, x)
		return y, y != nil
	}
	v := assignmentValue(n, x)
	if (g.endpoint == nil || g.descending) && g.offset == nil && !g.progress {
		from := beforeCursor(v)
		if as, ok := n.(*ir.AssignOpStmt); ok && as.AsOp == ir.OSUB && as.X == x && x.Type() == types.Types[types.TINT] && integerLiteral(as.Y, 1) {
			from = x
		}
		if from != nil {
			// 0 < from <= len(header) implies both that subtraction
			// cannot wrap and that from-1 is a valid index.
			g.strict, g.nonnegative, g.positive = false, false, true
			return from, true
		}
		if g.descending {
			y := copiedName(n, x)
			return y, y != nil
		}
		if currentLength(v, g.header) {
			return nil, !g.strict
		}
	}
	// Recognize a call tuple before considering the temporary holding
	// its second or subsequent result as a local copy.
	input, fact := assignedCount(n, x)
	if input == nil {
		if g.endpoint == nil {
			if v := assignmentValue(n, x); v != nil && integerLiteral(v, 0) {
				return nil, !g.strict && !g.progress
			}
		}
		name := copiedName(n, x)
		return name, name != nil
	}
	// Only copies and monotone advances preserve a lower endpoint.
	if g.endpoint != nil || !g.satisfiedBy(fact) {
		return nil, false
	}
	if g.offset == nil {
		return nil, input == g.header
	}
	s, ok := input.(*ir.SliceExpr)
	if !ok || s.Op() != ir.OSLICE && s.Op() != ir.OSLICESTR || len(s.Init()) != 0 || s.X != g.header || s.High != nil || s.Max != nil {
		return nil, false
	}
	if g.progress && !s.Bounded() {
		return nil, false
	}
	if s.Low == g.offset {
		return nil, true
	}
	// Index analysis may have folded the endpoint to a literal before
	// we saw the call. Prove the cursor had exactly that value at the
	// call, including on paths that do not execute the loop body.
	lit, ok := s.Low.(*ir.BasicLit)
	if !ok || bound(lit, -1) < 0 || len(lit.Init()) != 0 {
		return nil, false
	}
	cursor := g.offset
	*g = valueGoal{literal: lit}
	return cursor, true
}
