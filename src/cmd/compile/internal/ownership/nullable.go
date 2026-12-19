// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// A zero declaration can represent an empty slot. A moved owner
// cannot. Keep these distinct even when both have a nil drop slot.
func zeroSlot(v ir.Node) *ir.Name {
	p, ok := v.(*ir.Name)
	if !ok || p.Class != ir.PAUTO || p.Defn != nil || p.AutoTemp() || p.Addrtaken() || p.IsClosureVar() ||
		p.Type() == nil || !pointer(p.Type()) {
		return nil
	}
	return p
}

func nilTest(n ir.Node) *ir.Name {
	return zeroSlot(nilOperand(n))
}

// nilOperand returns the value compared to nil, in either order.
// A comparison with additional effects cannot establish a fact.
func nilOperand(n ir.Node) ir.Node {
	b, ok := n.(*ir.BinaryExpr)
	if !ok || b.Op() != ir.OEQ && b.Op() != ir.ONE || len(b.Init()) != 0 || len(b.X.Init()) != 0 || len(b.Y.Init()) != 0 {
		return nil
	}
	if ir.IsNil(b.Y) {
		return b.X
	}
	if ir.IsNil(b.X) {
		return b.Y
	}
	return nil
}

// Check every occurrence, including hidden operands. A store replaces
// the whole slot and goes through the usual replacement proof. A nil
// test or a scalar access cannot consume the owner. Transfers, aliases
// and captures require a stronger proof and disqualify the entire slot.
func nullableSlots(fn *ir.Func, pending map[*ir.Name]bool) ir.NameSet {
	if len(pending) == 0 {
		return nil
	}
	var reads, excluded ir.NameSet
	var visit func(ir.Node, ir.Node) bool
	visit = func(n, parent ir.Node) bool {
		if address, ok := n.(*ir.AddrExpr); ok {
			if access, ok := address.X.(*ir.StarExpr); ok {
				if slot := zeroSlot(access.X); slot != nil {
					excluded.Add(slot)
				}
			}
		}
		if cl, ok := n.(*ir.ClosureExpr); ok {
			for _, x := range cl.Func.ClosureVars {
				excluded.Add(x.Canonical())
			}
		}
		if p, ok := n.(*ir.Name); ok {
			if _, found := pending[p]; !found || zeroSlot(p) == nil || p.Curfn != fn {
				return false
			}
			switch x := parent.(type) {
			case *ir.Decl:
				if x.X == p && x.Op() == ir.ODCL {
					return false
				}
			case *ir.AssignStmt:
				if x.X == p && x.Y != p && (x.Y == nil || replacementSlot(x) == p) {
					return false
				}
			case *ir.StarExpr:
				if x.Op() == ir.ODEREF && x.X == p && scalar(x.Type()) {
					reads.Add(p)
					return false
				}
			case *ir.BinaryExpr:
				if nilTest(x) == p {
					reads.Add(p)
					return false
				}
			}
			excluded.Add(p)
			return false
		}
		return ir.DoChildrenWithHidden(n, func(x ir.Node) bool { return visit(x, n) })
	}
	for _, stmt := range fn.Body {
		visit(stmt, fn)
	}
	for p := range excluded {
		delete(reads, p)
	}
	return reads
}

// Tie each proof to one scalar access and the exact pointer it
// checks. A guard never makes another occurrence readable.
func (c *checker) recordDerefs(sites expressionFaults) {
	if len(c.nullable) == 0 {
		return
	}
	for _, site := range sites {
		access, ok := site.(*ir.StarExpr)
		if !ok {
			continue
		}
		p := zeroSlot(access.X)
		if !c.nullable.Has(p) {
			continue
		}
		if c.checkedDeref == nil {
			c.checkedDeref = make(map[*ir.StarExpr]*ir.Name)
		}
		c.checkedDeref[access] = p
	}
}

// A conjunction must have passed each term on its true edge. The
// dual rule applies to the false edge of a disjunction.
func (c *checker) presentOn(n ir.Node, truth bool, visit func(*ir.Name)) {
	if len(c.nullable) == 0 || len(n.Init()) != 0 {
		return
	}
	if n.Op() == ir.ONOT {
		c.presentOn(n.(*ir.UnaryExpr).X, !truth, visit)
		return
	}
	if b, ok := n.(*ir.LogicalExpr); ok && (truth && b.Op() == ir.OANDAND || !truth && b.Op() == ir.OOROR) {
		c.presentOn(b.X, truth, visit)
		c.presentOn(b.Y, truth, visit)
		return
	}
	if p := nilTest(n); p != nil && c.nullable.Has(p) && (n.Op() == ir.ONE) == truth && c.live[p] == 0 {
		visit(p)
	}
}
