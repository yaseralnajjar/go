// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

func borrowRuntimeCall(n ir.Node) string {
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

func borrowExchange(n ir.Node, owner *ir.Name, target string) bool {
	if borrowRuntimeCall(n) != target {
		return false
	}
	args := n.(*ir.CallExpr).Args
	return len(args) == 3 && ir.IsConst(args[2], constant.Bool) &&
		(ir.BoolVal(args[2]) && args[1] == owner || !ir.BoolVal(args[2]) && ir.IsNil(args[1]))
}

// Check the cleanup representation while the generated assignments are still
// present. Dead-auto elimination can later remove a slot and all its writes
// when the owner moves unconditionally.
func checkCaptureBindings(fn *ir.Func, drops map[*ir.Name]*ir.Name) {
	// A captured local without a slot must originate in stack storage.
	// Follow moves and identity relays through their original definitions.
	stack := make(map[*ir.Name]bool)
	var path []*ir.Name
	for _, owner := range fn.Dcl {
		if slot, ok := drops[owner]; !ok || slot != nil {
			continue
		}
		path = path[:0]
		for v := owner; !stack[v]; {
			as, ok := v.Defn.(*ir.AssignStmt)
			if !ok || as.X != v || as.Y == nil || len(path) >= len(fn.Dcl) {
				reject(owner, "captured owner requires a cleanup slot")
				return
			}
			path = append(path, v)
			src := as.Y
			if arg := relaySource(src); arg != nil {
				src = arg
			}
			if src.Op() == ir.ONEW {
				break
			}
			next, ok := src.(*ir.Name)
			if !ok || next.Class != ir.PAUTO || next.Curfn != fn {
				reject(owner, "captured owner requires a cleanup slot")
				return
			}
			v = next
		}
		for _, v := range path {
			stack[v] = true
		}
	}

	// In the generated block for a local-to-local move, clearing the old
	// slot immediately follows the definition of the new owner.
	initializers := make(map[*ir.Name]int)
	owners := make(map[*ir.Name]*ir.Name)
	for owner, slot := range drops {
		if slot != nil {
			owners[slot] = owner
		}
	}
	if len(owners) == 0 {
		return
	}
	receive := func(dst, value ir.Node, target string) {
		slot, _ := dst.(*ir.Name)
		owner := owners[slot]
		if owner == nil || !borrowExchange(value, owner, target) || !ir.IsNil(value.(*ir.CallExpr).Args[1]) {
			return
		}
		initializers[owner]++
	}
	var check func(ir.Node, ir.Node) bool
	check = func(n, next ir.Node) bool {
		if b, ok := n.(*ir.BlockStmt); ok {
			for i, stmt := range b.List {
				var following ir.Node
				if i+1 < len(b.List) {
					following = b.List[i+1]
				}
				if check(stmt, following) {
					return true
				}
			}
			return slices.ContainsFunc(b.Init(), func(n ir.Node) bool { return check(n, nil) })
		}
		if as, ok := n.(*ir.AssignStmt); ok {
			dst, _ := as.X.(*ir.Name)
			if dst != nil && dst.Class == ir.PAUTO && !dst.AutoTemp() && dst.Defn == as {
				src := as.Y
				if arg := relaySource(src); arg != nil {
					src = arg
				}
				v, _ := src.(*ir.Name)
				if slot := drops[v]; slot != nil {
					clear, ok := next.(*ir.AssignStmt)
					if !ok || clear.X != slot || !ir.IsNil(clear.Y) {
						reject(as, "captured owner move requires an immediate cleanup slot clear")
						return true
					}
				}
			}
			if v, ok := as.Y.(*ir.Name); ok && drops[v] != nil && as.X == drops[v] {
				initializers[v]++
			} else {
				receive(as.X, as.Y, "ownershipExchangePointer")
			}
		}
		if as, ok := n.(*ir.AssignListStmt); ok && len(as.Lhs) == 2 && len(as.Rhs) == 1 {
			receive(as.Lhs[0], as.Rhs[0], "ownershipWorkerExchangePointer")
		}
		return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return check(child, nil) })
	}
	if slices.ContainsFunc(fn.Body, func(n ir.Node) bool { return check(n, nil) }) {
		return
	}
	for _, v := range fn.Dcl {
		if drops[v] != nil && initializers[v] != 1 {
			reject(v, "captured owner requires a cleanup slot initializer")
			return
		}
	}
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
	if len(owners) == 0 {
		return true
	}
	var assignments ir.ReassignOracle
	assignments.Init(fn)
	for _, owner := range owners {
		if assignments.Reassigned(owner) {
			reject(owner, "captured source pointer changed after initialization")
			return false
		}
	}
	slotUse := func(slot, owner *ir.Name, parent ir.Node) bool {
		switch x := parent.(type) {
		case *ir.Decl:
			return x.X == slot
		case *ir.AssignStmt:
			return x.X == slot && (x.Y == owner || ir.IsNil(x.Y) || borrowExchange(x.Y, owner, "ownershipExchangePointer")) ||
				x.Y == slot && x.X == owner && owner.Defn == x
		case *ir.AssignListStmt:
			return len(x.Lhs) == 2 && x.Lhs[0] == slot && len(x.Rhs) == 1 && borrowExchange(x.Rhs[0], owner, "ownershipWorkerExchangePointer")
		case *ir.BinaryExpr:
			return x.Op() == ir.ONE && x.X == slot && ir.IsNil(x.Y)
		case *ir.CallExpr:
			return borrowRuntimeCall(x) == "ownershipFree" && len(x.Args) == 2 && x.Args[0] == slot && bound(x.Args[1], -1) == owner.Type().Elem().Size()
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
		if call, ok := n.(*ir.CallExpr); ok {
			switch borrowRuntimeCall(call) {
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
