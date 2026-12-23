// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// A hidden pointer argument is loaded at each synchronous call. The
// variable itself must retain its initial value while its owner is live.
func initializedPointer(v *ir.Name) bool {
	if v.Class == ir.PAUTO {
		as, ok := v.Defn.(*ir.AssignStmt)
		if !ok || !as.Def || as.X != v || as.Y == nil {
			return false
		}
	}
	return true
}

// Recognize the complete path to a scalar location. An aggregate encountered
// on the way may never be taken by address, passed or copied as a value.
func borrowProjection(n ir.Node, borrowed map[*ir.Name]bool) bool {
	return borrowed[scalarBorrowRoot(n)]
}

func scalarBorrowRoot(n ir.Node) *ir.Name {
	if n.Type() == nil || !scalar(n.Type()) {
		return nil
	}
	for len(n.Init()) == 0 {
		switch x := n.(type) {
		case *ir.StarExpr:
			v, _ := x.X.(*ir.Name)
			if x.Op() == ir.ODEREF {
				return v
			}
			return nil
		case *ir.SelectorExpr:
			if x.Selection == nil || x.Prealloc != nil {
				return nil
			}
			switch x.Op() {
			case ir.ODOTPTR:
				v, _ := x.X.(*ir.Name)
				return v
			case ir.ODOT:
				n = x.X
				continue
			}
		case *ir.IndexExpr:
			if x.Op() == ir.OINDEX && x.RType == nil && x.X.Type().IsArray() && x.Index.Op() == ir.OLITERAL && len(x.Index.Init()) == 0 {
				if i := bound(x.Index, -1); i >= 0 && i < x.X.Type().NumElem() {
					n = x.X
					continue
				}
			}
		}
		break
	}
	return nil
}

func readOnlyCaptures(fn *ir.Func, borrowed map[*ir.Name]bool) bool {
	return projectedUses(fn.Body, borrowed, false)
}

// projectedUses confines each pointer to scalar projections. An exclusive
// loan may also write those projections. A direct use (including rebinding
// the pointer) always fails, as does taking the address of a projection.
func projectedUses(body ir.Nodes, borrowed map[*ir.Name]bool, exclusive bool) bool {
	return checkProjections(body, borrowed, exclusive, nil)
}

// A map lends its entry exclusively until the last use. A synchronous
// call may reborrow it if the ordinary argument checker proves the
// binding. Keep closure captures and method bodies projection-only.
func (c *checker) entryUses(body ir.Nodes, v *ir.Name) bool {
	return checkProjections(body, map[*ir.Name]bool{v: true}, true, c.effects)
}

func checkProjections(body ir.Nodes, borrowed map[*ir.Name]bool, exclusive bool, entries *effects) bool {
	mentions := func(n ir.Node) bool {
		return n != nil && ir.Any(n, func(n ir.Node) bool {
			v, _ := n.(*ir.Name)
			return borrowed[v]
		})
	}
	var w nodeWalk
	w.visit = func(n ir.Node) bool {
		switch x := n.(type) {
		case *ir.Name:
			if !borrowed[x] {
				return false
			}
			if entries != nil {
				if call := immediateCall(x, w.parent); call != nil {
					entries.entryArgs = addBorrowSites(entries.entryArgs, call, x)
					return false
				}
			}
			return true
		case *ir.AddrExpr:
			if mentions(x.X) {
				return true
			}
		case *ir.AssignStmt:
			if !exclusive && mentions(x.X) {
				return true
			}
		case *ir.AssignOpStmt:
			if !exclusive && mentions(x.X) {
				return true
			}
		case *ir.AssignListStmt:
			if !exclusive && slices.ContainsFunc(x.Lhs, mentions) {
				return true
			}
		case *ir.RangeStmt:
			if mentions(x.Key) || mentions(x.Value) || mentions(x.X) {
				return true
			}
		case *ir.ClosureExpr, *ir.GoDeferStmt, *ir.InlinedCallExpr:
			return true
		}
		if exclusive && (borrowed[textProjection(n)] || borrowed[bufferProjection(n)]) {
			return false
		}
		return !borrowProjection(n, borrowed) && w.children(n)
	}
	return !slices.ContainsFunc(body, w.visit)
}

// CheckBorrowCaptures checks the frozen identities after escape chose the
// capture ABI and before walking introduces pointer arguments and addresses.
func CheckBorrowCaptures(p *ir.OwnershipClosure) bool {
	if p.Captures == nil {
		return true
	}
	fn := p.Literal.Func
	if len(p.Captures) != len(fn.ClosureVars) {
		return false
	}
	borrowed := make(map[*ir.Name]bool)
	for i, cap := range p.Captures {
		v := fn.ClosureVars[i]
		if v != cap.Inner || v.Outer != cap.Outer || v.Canonical() != cap.Outer || v.Type() != cap.Type || cap.Outer.Type() != cap.Type {
			return false
		}
		if pointer(v.Type()) {
			if !v.Byval() || cap.Outer.Addrtaken() || cap.Outer.Esc() == ir.EscHeap {
				return false
			}
			borrowed[v] = true
		}
	}
	return readOnlyCaptures(fn, borrowed)
}

// Keep transfer and cancellation writes out of a captured source variable.
// This preserves escape's Byval proof. Only the private drop slot may own
// the payload returned by a partially completed channel exchange.
func (c *checker) newCaptureDrop(v *ir.Name) *ir.Name {
	if _, captured := c.captureDrops[v]; !captured || !slices.Contains(c.heap, v) {
		return nil
	}
	slot := typecheck.TempAt(v.Pos(), c.fn, v.Type())
	c.captureDrops[v] = slot
	return slot
}

func (c *checker) dropSlot(v *ir.Name) *ir.Name {
	if slot := c.captureDrops[v]; slot != nil {
		return slot
	}
	return v
}
