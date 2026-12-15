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
	entries map[*ir.Name]bool
	drops   map[*ir.AssignStmt]*ir.Name
}

func bindOwnerSlot(fn *ir.Func, as *ir.AssignStmt, t *types.Type) *ir.Name {
	slot := fn.NewLocal(as.Pos(), typecheck.LookupNum(".ownershipSlot", len(fn.Dcl)), t)
	slot.Defn = as
	as.X, as.Def = slot, true
	as.PtrInit().Append(ir.NewDecl(as.Pos(), ir.ODCL, slot))
	return slot
}

func (plan *ownerSlotPlan) retire(body *ir.Nodes, slot *ir.Name, at ir.Node) {
	if plan.drops == nil {
		plan.drops = make(map[*ir.AssignStmt]*ir.Name)
	}
	// Keep the invalidation visible to ordinary liveness analysis.
	// Only this exact synthetic statement is a release instruction.
	as := ir.NewAssignStmt(at.Pos(), slot, ir.NewNilExpr(at.Pos(), slot.Type()))
	plan.drops[as] = slot
	body.Append(typecheck.Stmt(as))
}

// The synthetic assignment kills both the loan and the drop obligation.
// A conditional first store can leave a reserved slot empty. Its nil
// guard is the same one used on exceptional exits before the replacement.
func (c *checker) dropOwnerSlot(as *ir.AssignStmt, p *ir.Name) ir.Node {
	_, captured := c.captureDrops[p]
	if as.X != p || as.Y == nil || as.Y.Op() != ir.ONIL || len(as.Y.Init()) != 0 || as.Y.Type() != p.Type() || as.Def || len(as.Init()) != 0 ||
		c.frame != nil && c.frame[p] == nil || captured || p.Addrtaken() || p.Curfn != c.fn || p.Class != ir.PAUTO ||
		c.borrowRoots[p] != nil || !pointer(p.Type()) && !view(p.Type()) {
		reject(as, "invalid ownership slot retirement")
		return as
	}
	var i int
	guarded := c.live[p] == 0
	if guarded {
		i = slices.Index(c.heap, p)
		if !pointer(p.Type()) || c.pinned[p] || c.observed[p] || !slices.Contains(c.bindings, p) {
			reject(as, "replacement requires a bound owner slot")
			return as
		}
		// An unconditional move already transferred the cleanup slot
		// to its new binding. A conditional move keeps a guarded slot
		// in this scope, nil only along paths that transferred it.
		if i < 0 {
			return ir.NewBlockStmt(as.Pos(), nil)
		}
		if !c.guarded[p] || c.frame != nil {
			reject(as, "replacement requires a guarded slot after a partial move")
			return as
		}
	} else {
		if c.live[p] != c.depth {
			reject(as, "replacement requires an owner in the same scope")
			return as
		}
		_, slot, ok := c.move(as, p)
		if !ok {
			return as
		}
		if slot < 0 {
			return ir.NewBlockStmt(as.Pos(), nil)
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
			drop = dropSlice(as.Pos(), record)
		} else if bytes := c.fixed[p]; bytes > 0 {
			drop = dropFixedSlice(as.Pos(), p, bytes)
		} else {
			reject(as, "missing storage for promoted slice")
			return as
		}
	} else {
		drop = dropPointer(as.Pos(), p, guarded)
	}
	if def := c.frame[p]; def != nil {
		call, _ := def.Y.(*ir.CallExpr)
		calls := typecheck.Target.OwnershipFrameCalls[c.fn]
		fact := calls[call]
		if fact.Owner != p || fact.EarlyDrop != nil || guarded {
			reject(as, "invalid early release in allocation frame")
			return as
		}
		fact.EarlyDrop = drop
		calls[call] = fact
	}
	c.heap = slices.Delete(c.heap, i, i+1)
	return drop
}
