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

// Recognize the complete path to a scalar load. An aggregate encountered
// on the way may never be taken by address, passed or copied as a value.
func captureProjection(n ir.Node, borrowed map[*ir.Name]bool) bool {
	if n.Type() == nil || !scalar(n.Type()) {
		return false
	}
	for len(n.Init()) == 0 {
		switch x := n.(type) {
		case *ir.StarExpr:
			v, _ := x.X.(*ir.Name)
			return borrowed[v]
		case *ir.SelectorExpr:
			switch x.Op() {
			case ir.ODOTPTR:
				v, _ := x.X.(*ir.Name)
				return borrowed[v]
			case ir.ODOT:
				n = x.X
				continue
			}
		case *ir.IndexExpr:
			if x.Op() == ir.OINDEX && x.X.Type().IsArray() && len(x.Index.Init()) == 0 {
				if i := bound(x.Index, -1); i >= 0 && i < x.X.Type().NumElem() {
					n = x.X
					continue
				}
			}
		}
		break
	}
	return false
}

func readOnlyCaptures(fn *ir.Func, borrowed map[*ir.Name]bool) bool {
	mentions := func(n ir.Node) bool {
		return n != nil && ir.Any(n, func(n ir.Node) bool {
			v, _ := n.(*ir.Name)
			return borrowed[v]
		})
	}
	var invalid func(ir.Node) bool
	invalid = func(n ir.Node) bool {
		switch x := n.(type) {
		case *ir.Name:
			return borrowed[x]
		case *ir.AddrExpr:
			if mentions(x.X) {
				return true
			}
		case *ir.AssignStmt:
			if mentions(x.X) {
				return true
			}
		case *ir.AssignOpStmt:
			if mentions(x.X) {
				return true
			}
		case *ir.AssignListStmt:
			if slices.ContainsFunc(x.Lhs, mentions) {
				return true
			}
		case *ir.RangeStmt:
			if mentions(x.Key) || mentions(x.Value) || mentions(x.X) {
				return true
			}
		case *ir.ClosureExpr, *ir.GoDeferStmt, *ir.InlinedCallExpr:
			return true
		}
		return !captureProjection(n, borrowed) && ir.DoChildrenWithHidden(n, invalid)
	}
	return !slices.ContainsFunc(fn.Body, invalid)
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

// CheckBorrowDrops validates the generated cleanup bookkeeping before order.
// A source name remains stable and cannot free storage through its stale bits.
// Its private slot can be copied, cleared, freed or filled by a single exchange.
func CheckBorrowDrops(fn *ir.Func) bool {
	drops := typecheck.Target.OwnershipBorrowDrops[fn]
	if len(drops) == 0 {
		return true
	}
	owners := make(map[*ir.Name]*ir.Name)
	for owner, slot := range drops {
		if slot != nil {
			if !slot.AutoTemp() || slot.Curfn != fn || slot.Addrtaken() || slot.Esc() == ir.EscHeap ||
				slot.Type() != owner.Type() || owners[slot] != nil {
				reject(owner, "invalid captured owner cleanup slot")
				return false
			}
			owners[slot] = owner
		}
	}
	runtimeCall := func(n ir.Node) string {
		call, ok := n.(*ir.CallExpr)
		if !ok || call.Op() != ir.OCALLFUNC {
			return ""
		}
		name, _ := call.Fun.(*ir.Name)
		if name == nil || name.Class != ir.PFUNC || name.Sym().Pkg != ir.Pkgs.Runtime {
			return ""
		}
		return name.Sym().Name
	}
	exchange := func(n ir.Node, owner *ir.Name, target string) bool {
		if runtimeCall(n) != target {
			return false
		}
		args := n.(*ir.CallExpr).Args
		return len(args) == 3 && (args[1] == owner || ir.IsNil(args[1]))
	}
	slotUse := func(slot, owner *ir.Name, parent ir.Node) bool {
		switch x := parent.(type) {
		case *ir.Decl:
			return x.X == slot
		case *ir.AssignStmt:
			return x.X == slot && (x.Y == owner || ir.IsNil(x.Y) || exchange(x.Y, owner, "ownershipExchangePointer")) ||
				x.Y == slot && x.X == owner && owner.Defn == x
		case *ir.AssignListStmt:
			return len(x.Lhs) == 2 && x.Lhs[0] == slot && len(x.Rhs) == 1 && exchange(x.Rhs[0], owner, "ownershipWorkerExchangePointer")
		case *ir.BinaryExpr:
			return x.Op() == ir.ONE && x.X == slot && ir.IsNil(x.Y)
		case *ir.CallExpr:
			return runtimeCall(x) == "ownershipFree" && len(x.Args) == 2 && x.Args[0] == slot
		}
		return false
	}
	var invalid func(ir.Node, ir.Node) bool
	invalid = func(n, parent ir.Node) bool {
		if v, ok := n.(*ir.Name); ok {
			if owner := owners[v]; owner != nil && !slotUse(v, owner, parent) {
				reject(v, "invalid use of captured owner cleanup slot")
				return true
			}
		}
		if x, ok := n.(*ir.AssignStmt); ok {
			v, _ := x.X.(*ir.Name)
			if drops[v] != nil && v.Defn != x {
				reject(x, "captured source pointer changed after initialization")
				return true
			}
		}
		if call, ok := n.(*ir.CallExpr); ok {
			switch runtimeCall(call) {
			case "ownershipFree":
				if len(call.Args) == 2 {
					v, _ := call.Args[0].(*ir.Name)
					if drops[v] != nil {
						reject(call, "captured owner freed outside its cleanup slot")
						return true
					}
				}
			case "ownershipExchangePointer", "ownershipWorkerExchangePointer":
				if len(call.Args) == 3 {
					v, _ := call.Args[1].(*ir.Name)
					if slot := drops[v]; slot != nil && !slotUse(slot, v, parent) {
						reject(call, "pointer exchange bypasses captured owner cleanup slot")
						return true
					}
				}
			}
		}
		return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return invalid(child, n) })
	}
	return !slices.ContainsFunc(fn.Body, func(n ir.Node) bool { return invalid(n, nil) })
}
