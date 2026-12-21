// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Constant-key map entries and promoted record leaves both have stable
// local identities. Map insertion always transfers the owner. Both kinds
// of storage may cease to exist before the end of the lexical scope.
type ownerSlotPlan struct {
	guards  entryGuards // explicit lookups with a later guard
	pending ir.NameSet  // private owners awaiting a parallel store
	entries map[*ir.Name]bool
	lookups map[*ir.AssignStmt]*ir.Name // these bindings must borrow the entry
	drops   slotRetirements
}

func bindOwnerSlot(fn *ir.Func, as *ir.AssignStmt, t *types.Type) *ir.Name {
	slot := declareOwnerSlot(fn, as, t)
	as.X, as.Def = slot, true
	return slot
}

func declareOwnerSlot(fn *ir.Func, as ir.Stmt, t *types.Type) *ir.Name {
	slot := fn.NewLocal(as.Pos(), typecheck.LookupNum(".ownershipSlot", len(fn.Dcl)), t)
	slot.Defn = as
	as.PtrInit().Append(ir.NewDecl(as.Pos(), ir.ODCL, slot))
	return slot
}

func (plan *ownerSlotPlan) retire(body *ir.Nodes, slot *ir.Name, at ir.Node) {
	if plan.drops == nil {
		plan.drops = make(slotRetirements)
	}
	// Keep the invalidation visible to ordinary liveness analysis.
	// Only this exact synthetic statement is a release instruction.
	as := ir.NewAssignStmt(at.Pos(), slot, ir.NewNilExpr(at.Pos(), slot.Type()))
	plan.drops[as] = slot
	body.Append(typecheck.Stmt(as))
}

// A retirement has the shape of a nil assignment, but only the exact
// statement emitted for this slot may end its lifetime without a read.
type slotRetirements map[*ir.AssignStmt]*ir.Name

func (drops slotRetirements) slot(as *ir.AssignStmt) *ir.Name {
	p := drops[as]
	if p == nil || as.X != p || as.Def || len(as.Init()) != 0 ||
		as.Y == nil || as.Y.Op() != ir.ONIL || as.Y.Type() != p.Type() || len(as.Y.Init()) != 0 {
		return nil
	}
	return p
}

func (c *checker) dropOwnerSlot(as *ir.AssignStmt, p *ir.Name) ir.Node {
	if c.ownerSlots.drops.slot(as) != p {
		reject(as, "invalid ownership slot retirement")
		return as
	}
	// A checked reborrow has no drop obligation. Invalidate only this
	// name. Descendants still refer to the original backing owner.
	if root := c.borrowRoots[p]; root != nil && c.reborrows[p].root == root &&
		c.live[p] == 0 && c.frame[p] == nil && c.growing[p] == nil && c.fixed[p] == 0 {
		delete(c.borrowRoots, p)
		return ir.NewBlockStmt(as.Pos(), nil)
	}
	return c.retireOwner(as, p)
}

// retireOwner removes a local cleanup obligation before scope exit.
// A frame release is also recorded for independent checking after
// escape analysis, including every subsequent use of a derived view.
func (c *checker) retireOwner(at ir.Node, p *ir.Name) ir.Node {
	_, captured := c.captureDrops[p]
	if c.frame != nil && c.frame[p] == nil || captured || p.Addrtaken() || p.Curfn != c.fn || p.Class != ir.PAUTO ||
		c.borrowRoots[p] != nil || !pointer(p.Type()) && !view(p.Type()) {
		reject(at, "invalid ownership slot retirement")
		return at
	}
	var i int
	guarded := c.live[p] == 0
	if guarded {
		i = slices.Index(c.heap, p)
		if !pointer(p.Type()) || c.pinned[p] || c.observed[p] || !slices.Contains(c.bindings, p) {
			reject(at, "replacement requires a bound owner slot")
			return at
		}
		// An unconditional move already transferred the cleanup slot
		// to its new binding. A conditional move keeps a guarded slot
		// in this scope, nil only along paths that transferred it.
		if i < 0 {
			return ir.NewBlockStmt(at.Pos(), nil)
		}
		if !c.guarded[p] || c.frame != nil {
			reject(at, "replacement requires a guarded slot after a partial move")
			return at
		}
	} else {
		if c.live[p] != c.depth {
			reject(at, "replacement requires an owner in the same scope")
			return at
		}
		if c.pinned[p] && pointer(p.Type()) && c.depth == 1 && c.frame == nil && !c.observed[p] {
			return c.retireDeferred(at, p)
		}
		_, slot, ok := c.move(at, p)
		if !ok {
			return at
		}
		if slot < 0 {
			return ir.NewBlockStmt(at.Pos(), nil)
		}
		i = slot
	}
	var drop ir.Node
	if view(p.Type()) {
		// A promoted slice starts with nil or stack storage. Only a
		// later growth can leave it with a heap obligation, even if
		// the slice was subsequently truncated to length zero.
		record := c.growing[p]
		if record != nil {
			drop = dropSlice(at.Pos(), record)
		} else if bytes := c.fixed[p]; bytes > 0 {
			drop = dropFixedSlice(at.Pos(), p, bytes)
		} else {
			reject(at, "missing storage for promoted slice")
			return at
		}
	} else {
		drop = dropPointer(at.Pos(), p, guarded)
	}
	if def := c.frame[p]; def != nil {
		_, rhs := frameBinding(def)
		call, _ := rhs.(*ir.CallExpr)
		calls := typecheck.Target.OwnershipFrameCalls[c.fn]
		fact := calls[call]
		if fact.Owner != p || fact.EarlyDrop != nil || guarded {
			reject(at, "invalid early release in allocation frame")
			return at
		}
		fact.EarlyDrop = drop
		calls[call] = fact
	}
	c.heap = slices.Delete(c.heap, i, i+1)
	return drop
}

// A synthetic retirement invalidates the path, not a pointer already
// saved by defer. Only a function-local owner can reach this point.
// Its last registration reserves a cleanup slot before the retirement.
// The slot remains empty on paths where no registration ran.
func (c *checker) retireDeferred(at ir.Node, p *ir.Name) ir.Node {
	keep := c.deferredSlots[p]
	if keep.slot == nil || keep.active == nil || !slices.Contains(c.heap, keep.slot) {
		reject(at, "missing cleanup slot for a deferred argument")
		return at
	}
	delete(c.live, p)
	i := slices.Index(c.heap, p)
	if i < 0 {
		// The saved pointer keeps its stack allocation live.
		return ir.NewBlockStmt(at.Pos(), nil)
	}
	guard := keep.displace(at, p, false)
	if !keep.validGuard(guard, p, false) {
		reject(at, "invalid deferred retirement")
		return at
	}
	c.heap = slices.Delete(c.heap, i, i+1)
	return guard
}

// Splitting a map replaces m[k] with a local slot. A lookup must never
// become a last-use move from that slot, including when the selection
// analysis rejected the candidate or could not build its graph.
func (slots *ownerSlotPlan) checkLookups(plans map[*ir.Name]*joinedLoan) {
	for as, slot := range slots.lookups {
		x, _ := as.X.(*ir.Name)
		plan := plans[x]
		if !slots.entries[slot] || as.Y != slot || plan == nil || plan.sources[as] != whole(slot) {
			reject(as, "map entry requires a borrow ending before replacement or removal")
		}
	}
}
