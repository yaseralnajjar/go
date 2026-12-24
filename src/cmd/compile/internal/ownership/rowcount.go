// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"internal/buildcfg"

	"cmd/compile/internal/ir"
)

// rowAccumulator identifies a local accumulator, optionally copied to the
// allocation operand. The definition alone is not a reaching proof.
func rowAccumulator(fn *ir.Func, m *ir.MakeExpr) (size, sum *ir.Name) {
	n, k := variableSlice(m)
	x, ok := k.(*ir.Name)
	local := func(v *ir.Name) bool {
		return v.Curfn == fn && v.Class == ir.PAUTO && !v.IsClosureVar() && !v.Addrtaken()
	}
	if !ok || !local(x) || n != k && !integerLiteral(n, 0) {
		return nil, nil
	}
	if as, ok := x.Defn.(*ir.AssignStmt); ok && as.X == x {
		if y, ok := as.Y.(*ir.Name); ok && local(y) && x != y {
			return x, y
		}
	}
	return x, x
}

// Each committed clone justifies one addition of its length. Require the
// append on every incoming edge, with no intervening evaluation. The
// saved count introduced by foldRowTransfers must immediately precede
// that same append. Neither the source nor the count may be aliased.
func (c *checker) countedRow(f *forwardFlow, p *flowPoint, v ir.Node) *ir.Name {
	if len(p.pred) != 1 || len(v.Init()) != 0 {
		return nil
	}
	prev := p.pred[0]
	as, ok := f.stmt[prev].(*ir.AssignStmt)
	if !ok || as.Def || len(as.Init()) != 0 {
		return nil
	}
	rows, ok := as.X.(*ir.Name)
	if !ok || !rowSlice(rows.Type()) || !selfAppend(as, rows) {
		return nil
	}
	call := as.Y.(*ir.CallExpr)
	src, ok := verifiedRowSource(call, c.growing[rows]).(*ir.Name)
	if !ok || src.Addrtaken() || src.IsClosureVar() || src.Curfn != c.fn {
		return nil
	}
	if x, ok := v.(*ir.Name); ok {
		if len(prev.pred) != 1 || x.Addrtaken() || x.IsClosureVar() || x.Class != ir.PAUTO || x.Curfn != c.fn {
			return nil
		}
		save, ok := f.stmt[prev.pred[0]].(*ir.AssignStmt)
		if !ok || save.X != x {
			return nil
		}
		v = save.Y
	}
	if !currentLength(v, src) {
		return nil
	}
	return rows
}

// A final window can overlap a counted row. Bound it independently
// using the capacity of every possible backing array. In particular,
// a growing slice may have been remapped and does not inherit the
// address limit of a fresh allocation.
func (c *checker) boundedTail(v ir.Node, width int64) bool {
	length, ok := v.(*ir.UnaryExpr)
	if !ok || length.Op() != ir.OLEN || len(v.Init()) != 0 {
		return false
	}
	x, ok := length.X.(*ir.Name)
	if !ok || !fixedSlice(x.Type()) || x.Type().Elem().Size() < width {
		return false
	}
	fixed := func(p *ir.Name) bool {
		if p == nil || !fixedSlice(p.Type()) || p.Curfn != c.fn || p.Class != ir.PAUTO || p.Addrtaken() || p.IsClosureVar() || ir.Reassigned(p) {
			return false
		}
		if n := c.fixed[p]; n > 0 && n <= maxOwnedBytes-rowAddressLimit {
			return true
		}
		as, ok := p.Defn.(*ir.AssignStmt)
		if !ok || as.X != p || !as.Def {
			return false
		}
		limit := (maxOwnedBytes - rowAddressLimit) / width
		switch n := as.Y.(type) {
		case *ir.MakeExpr:
			_, capacity, ok := fixedDimensions(n)
			return ok && capacity <= limit
		case *ir.CompLitExpr:
			return n.Op() == ir.OSLICELIT && n.Len >= 0 && n.Len <= limit
		}
		return false
	}
	if plan := c.joined[x]; plan != nil && len(plan.roots) != 0 {
		for root := range plan.roots {
			if !fixed(root) {
				return false
			}
		}
		return true
	}
	if l, ok := c.reborrows[x]; ok {
		return fixed(l.root)
	}
	return fixed(x)
}

const rowAddressLimit = 1 << 47

// Each counted row owns distinct storage until its collection is
// drained. Thus the sum is bounded by the address space, regardless of
// the number of loop trips. Allow one additional slice, even if it
// overlaps a row. Linux/amd64 keeps unhinted mmap (ownershipMap) in
// the low 47 bits even with five-level paging. Do not assume this on
// other targets. Both bounds are in bytes, not elements.
func (c *checker) rowCountSize(f *forwardFlow, entry, at *flowPoint, m *ir.MakeExpr) bool {
	size, sum := rowAccumulator(c.fn, m)
	if size == nil || m.Type().Elem().Size() <= 0 || buildcfg.GOOS != "linux" || buildcfg.GOARCH != "amd64" {
		return false
	}
	// A communication inside select shares the dispatch point with
	// other cases. Never miss such a write, or attribute it to all
	// paths. Every write must have its own statement in the graph.
	writes := make(map[ir.Node]bool)
	for _, n := range f.stmt {
		if writesIndex(n, size, sum) {
			writes[n] = true
		}
	}
	if ir.Any(c.fn, func(n ir.Node) bool {
		return writesIndex(n, size, sum) && !writes[n]
	}) {
		return false
	}

	width := m.Type().Elem().Size()
	type state struct {
		rows   *ir.Name // collection keeping the counted storage live
		valid  bool     // sum is bounded for the current generation
		tail   bool     // one length independent of the collection was added
		copied bool     // size holds a previously proven sum
	}
	return checkFlowStates(f, entry, state{}, func(p *flowPoint, s state) (state, bool) {
		if p == at {
			if size == sum {
				return s, s.valid
			}
			return s, s.copied
		}
		stmt := f.stmt[p]
		as, _ := stmt.(*ir.AssignStmt)
		if size != sum && writesIndex(stmt, size, nil) {
			s.copied = s.valid && as != nil && as.Y == sum
		}
		if rows := s.rows; rows != nil {
			replaced := writesIndex(stmt, rows, nil) && (as == nil || !selfAppend(as, rows))
			drained := borrowRuntimeCall(stmt) == "ownershipDropRows" && stmt.(*ir.CallExpr).Args[0] == rows
			if replaced || drained {
				s.valid = false
			}
		}
		if !writesIndex(stmt, sum, nil) {
			return s, true
		}
		if as != nil && (as.Y == nil || integerLiteral(as.Y, 0)) {
			return state{valid: true, copied: s.copied}, true
		}
		add, ok := stmt.(*ir.AssignOpStmt)
		if !ok || !s.valid || add.AsOp != ir.OADD || len(add.Init()) != 0 {
			s.valid = false
			return s, true
		}
		if rows := c.countedRow(f, p, add.Y); rows != nil {
			s.valid = (s.rows == nil || s.rows == rows) && rows.Type().Elem().Elem().Size() >= width
			s.rows = rows
		} else {
			s.valid = !s.tail && c.boundedTail(add.Y, width)
			s.tail = true
		}
		return s, true
	})
}

func (c *checker) hasRowStorage() bool {
	for x := range c.growing {
		if rowSlice(x.Type()) {
			return true
		}
	}
	return false
}
