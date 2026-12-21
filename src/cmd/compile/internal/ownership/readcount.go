// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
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
func assignedCount(stmt ir.Node, x *ir.Name) (*ir.Name, bool) {
	if as, ok := stmt.(*ir.AssignStmt); ok && as.Op() == ir.OAS && as.X == x {
		if call, ok := as.Y.(*ir.CallExpr); ok {
			return lengthArgument(call, typecheck.Target), false
		}
		return nil, false
	}
	as, ok := stmt.(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OAS2 || len(as.Lhs) != 2 || as.Lhs[0] != x {
		return nil, false
	}
	return tupleCount(as.Rhs)
}

type countSites struct {
	countProofs
	points map[ir.Node]*flowPoint
	uses   []countUse
}

type countUse struct {
	site  ir.Node
	buf   *ir.Name
	proof *valueProof
}

func (c countProofs) recordUses(funcs []*ir.Func) {
	for _, fn := range funcs {
		if !ir.Any(fn, func(n ir.Node) bool {
			switch as := n.(type) {
			case *ir.AssignListStmt:
				if as.Op() == ir.OAS2 {
					buf, _ := tupleCount(as.Rhs)
					return buf != nil
				}
			case *ir.AssignStmt:
				if call, ok := as.Y.(*ir.CallExpr); ok {
					return lengthArgument(call, typecheck.Target) != nil
				}
			}
			return false
		}) {
			continue
		}
		sites := &countSites{countProofs: c, points: make(map[ir.Node]*flowPoint)}
		ir.Visit(fn, func(n ir.Node) {
			if x, _, _ := countOperand(n); x != nil && x.Class == ir.PAUTO {
				sites.points[n] = nil
			}
		})
		if len(sites.points) != 0 {
			values := valueFlow{counts: sites}
			values.analyze(fn)
		}
	}
}

// A comparison needs only the upper bound, except when excluding zero.
// A negative failure result can be nonzero even for an empty buffer.
// A slice always requires both bounds against its own input header.
func countOperand(n ir.Node) (x, buf *ir.Name, nonnegative bool) {
	switch v := n.(type) {
	case *ir.BinaryExpr:
		switch v.Op() {
		case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE:
			value, op, k := limitOperands(v)
			if k >= 0 {
				x, _ = value.(*ir.Name)
				nonnegative = k == 0 && (op == ir.OEQ || op == ir.ONE)
			}
		}
	case *ir.SliceExpr:
		if v.Op() != ir.OSLICE || v.Max != nil || len(v.Init()) != 0 {
			return
		}
		buf, _ = v.X.(*ir.Name)
		if buf == nil {
			return
		}
		if v.High == nil {
			x, _ = v.Low.(*ir.Name)
		} else if v.Low == nil || integerLiteral(v.Low, 0) {
			x, _ = v.High.(*ir.Name)
		}
		nonnegative = true
	}
	return
}

func countOrigin(n ir.Node, x *ir.Name) *ir.Name {
	buf, _ := assignedCount(n, x)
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
		x, buf, both := countOperand(site)
		if buf == nil {
			buf = r.candidate(p, x, countOrigin)
		}
		if buf == nil || buf.Curfn != fn || buf.IsClosureVar() || buf.Class != ir.PPARAM && buf.Class != ir.PAUTO || buf.Addrtaken() || oracle().Reassigned(buf) {
			continue
		}
		goal := valueGoal{header: buf, nonnegative: both}
		sites.uses = append(sites.uses, countUse{site, buf, r.require(r.need(p, x, goal))})
	}
	r.solve()
	for _, use := range sites.uses {
		if use.proof.failed {
			continue
		}
		switch s := use.site.(type) {
		case *ir.BinaryExpr:
			sites.guards[s] = use.buf
		case *ir.SliceExpr:
			sites.windows[s] = use.buf
			s.SetBounded(true)
		}
	}
}
