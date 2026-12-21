// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// An independent slot can retain its cleanup obligation across a
// move and a later store. A capture may have a separate drop location.
func (c *checker) independentSlot(p *ir.Name) bool {
	_, captured := c.captureDrops[p]
	return p.Class == ir.PAUTO && p.Curfn == c.fn && !p.AutoTemp() && !p.Addrtaken() && !p.IsClosureVar() && !captured
}

func (c *checker) trackSlot(p *ir.Name, depth int) {
	if c.slotDepth == nil {
		c.slotDepth = make(map[*ir.Name]int)
	}
	c.slotDepth[p] = depth
}

// reserveOwner registers a conditional drop without granting read access.
// A declaration in a loop starts empty on each execution.
func (c *checker) reserveOwner(as *ir.AssignStmt) bool {
	if c.frame != nil || len(as.Init()) != 1 {
		return false
	}
	d, ok := as.Init()[0].(*ir.Decl)
	if !ok || d.X != as.X || len(d.Init()) != 0 || !c.pending[d.X] && !c.nullable.Has(d.X) {
		return false
	}
	p := d.X
	if !c.independentSlot(p) {
		return false
	}
	c.trackSlot(p, c.depth)
	if !c.pending[p] {
		return true // never assigned, so there is no release obligation
	}
	if c.reservations == nil {
		c.reservations = make(reservations)
	}
	c.reservations[p] = as
	c.guardDrop(p)
	c.heap = append(c.heap, p)
	c.bindings = append(c.bindings, p)
	return true
}

// replacementSlot excludes declarations, receives and identity relays,
// which already have separate ownership and cancellation checks.
func replacementSlot(n *ir.AssignStmt) *ir.Name {
	p, ok := n.X.(*ir.Name)
	if !ok || p.Defn == n || p.Type() == nil || !pointer(p.Type()) ||
		n.Y == nil || n.Y.Op() == ir.ORECV || relaySource(n.Y) != nil {
		return nil
	}
	return p
}

func pointerAssignment(n *ir.AssignListStmt) bool {
	if n.Op() != ir.OAS2 || len(n.Lhs) != len(n.Rhs) || len(n.Lhs) == 0 {
		return false
	}
	hasPointer := false
	for _, x := range n.Lhs {
		if ir.IsBlank(x) || x.Type() == nil {
			return false
		}
		switch {
		case pointer(x.Type()):
			hasPointer = true
		case plainResult(x.Type()) && x.Op() == ir.ONAME:
		default:
			return false
		}
	}
	return hasPointer
}

// A mixed assignment stages pointer-free calls in the same order as fresh
// owners. A plain input name must have a value that is stable across
// those calls, since the original assignment can read it later.
func stableInput(v ir.Node) bool {
	switch x := v.(type) {
	case *ir.Name:
		return (x.Class == ir.PAUTO || x.Class == ir.PPARAM || x.Class == ir.PPARAMOUT) && !x.Addrtaken() && !x.IsClosureVar()
	case *ir.BasicLit:
		return true
	case *ir.CallExpr:
		return directTarget(x) != nil && !x.GoDefer
	}
	return false
}

// Every deferred argument that can survive replacement has two
// lifetimes. The flag belongs to the owner variable. The cleanup
// slot belongs to one generation and must never be overwritten.
type retainedOwner struct {
	active *ir.Name
	slot   *ir.Name
}

// Register only after argument evaluation. A skipped registration must
// not prolong the life of the next displaced owner. Multiple readers
// of the same generation need just one release, even across a join.
//
// Pointer arguments cannot be deferred in a loop. Each registration
// site therefore executes at most once. Give it fresh storage while
// keeping the same activation flag on all incoming paths.
func (c *checker) deferOwner(at ir.Node, p *ir.Name) {
	pos := at.Pos()
	keep := c.deferredSlots[p]
	if keep.active == nil {
		keep.active = typecheck.TempAt(pos, c.fn, types.Types[types.TBOOL])
		c.deferInit.Append(typecheck.Stmt(ir.NewAssignStmt(pos, keep.active, ir.NewBool(pos, false))))
	}
	c.deferMarks.Append(typecheck.Stmt(ir.NewAssignStmt(pos, keep.active, ir.NewBool(pos, true))))
	keep.slot = typecheck.TempAt(pos, c.fn, p.Type())
	c.deferInit.Append(typecheck.Stmt(ir.NewAssignStmt(pos, keep.slot, nil)))
	c.guardDrop(keep.slot)
	c.deferredDrops = append(c.deferredDrops, keep.slot)
	c.deferredSlots[p] = keep
}

// Publish the displaced owner only on the first store after a
// registration. A skipped store leaves the bit set for the next one.
func (keep retainedOwner) displace(at ir.Node, old *ir.Name, maybeEmpty bool) *ir.IfStmt {
	pos := at.Pos()
	save := ir.NewAssignStmt(pos, keep.slot, old)
	clear := ir.NewAssignStmt(pos, keep.active, ir.NewBool(pos, false))
	return typecheck.Stmt(ir.NewIfStmt(pos, keep.active, ir.Nodes{save, clear}, ir.Nodes{dropPointer(pos, old, maybeEmpty)})).(*ir.IfStmt)
}

// replaceable requires an independent cleanup slot. A pending defer or
// range may still read the old generation after a store to the variable.
// A live pointer reborrow forbids the store in inferReborrows. Slice
// assignments cannot retain a view of a pointer's backing array.
func (c *checker) replaceable(at ir.Node, p *ir.Name, destination bool) bool {
	switch {
	case !c.independentSlot(p):
		reject(at, "pointer replacement requires an uncaptured local owner")
	case c.frame != nil:
		reject(at, "cannot transfer or reassign an owner in a fixed allocation frame")
	case p.Defn == at:
		return true
	case c.live[p] <= 0 || !slices.Contains(c.heap, p):
		reject(at, "pointer replacement requires a live heap owner")
	case !destination && (c.observed[p] || c.pinned[p]):
		reject(at, "cannot move an owner borrowed by defer")
	case c.pinned[p] && c.deferredSlots[p].slot == nil:
		reject(at, "cannot prove cleanup for owner borrowed by defer")
	default:
		for _, loop := range c.loops {
			if loop.rangeRoot == p {
				reject(at, "cannot replace an owner borrowed by range")
				return false
			}
		}
		return true
	}
	return false
}

// replace handles whole pointer slots. A destination either owns one
// allocation or is empty after an explicit nil store. Its cleanup slot
// survives both states. The usual join and loop checks require definite
// initialization before a subsequent read.
func (c *checker) replace(n ir.Node, lhs, rhs ir.Nodes) ir.Node {
	pos := n.Pos()
	dst := make(map[*ir.Name]bool)
	var maybe map[ir.Node]bool
	for _, x := range lhs {
		p, ok := x.(*ir.Name)
		if !ok {
			reject(n, "pointer replacement requires whole local variables")
			return n
		}
		if plainResult(p.Type()) {
			if p.Class != ir.PAUTO && p.Class != ir.PPARAM && p.Class != ir.PPARAMOUT || p.IsClosureVar() || p.AutoTemp() {
				reject(n, "mixed assignment requires local pointer-free destinations")
				return n
			}
			c.write(p)
			continue
		}
		// An empty or conditionally initialized slot cannot be read.
		// It can receive a new generation if its drop is still registered.
		if c.restoreDepth(p) != 0 && slices.Contains(c.heap, p) {
			if maybe == nil {
				maybe = make(map[ir.Node]bool)
			}
			maybe[p] = true
		} else if !c.replaceable(n, p, true) {
			return n
		}
		dst[p] = true
	}

	// Check all operands in the entry state. Neither a fresh allocation
	// nor a synchronous borrower consumes a sibling's input.
	before := base.Errors()
	moved := make(map[*ir.Name]bool)
	var cleared ir.NameSet
	for i, v := range rhs {
		if !types.Identical(lhs[i].Type(), v.Type()) || len(v.Init()) != 0 {
			reject(n, "pointer replacement requires matching operand types")
			return n
		}
		if plainResult(lhs[i].Type()) {
			if !stableInput(v) || smallAggregate(v.Type()) && v.Op() != ir.OCALLFUNC {
				reject(n, "mixed assignment requires a stable scalar or a direct call")
				return n
			}
			c.copyOperand(v)
			continue
		}
		p := lhs[i].(*ir.Name)
		if cleared.Has(p) {
			reject(n, "an empty store must be the final assignment to its slot")
			return n
		}
		if plainNil(v) {
			if p.Defn == n || c.observed[p] {
				reject(n, "cannot clear a new or deferred capture slot")
				return n
			}
			cleared.Add(p)
			continue
		}
		switch v := v.(type) {
		case *ir.Name:
			if moved[v] {
				reject(n, "cannot transfer the same owner twice")
				return n
			}
			// A late-bound capture follows the slot. A simultaneous
			// replacement preserves it across a transfer, whereas a
			// snapshot must keep the old allocation until its defer.
			if !c.replaceable(n, v, dst[v] && !c.pinned[v]) {
				return n
			}
			moved[v] = true
		case *ir.CallExpr:
			if relaySource(v) != nil || !freshPointerCall(v, true) {
				reject(n, "pointer replacement requires a fresh result")
				return n
			}
			c.call(v, false)
			c.factoryCalls = append(c.factoryCalls, v)
		default:
			if v.Op() != ir.ONEW || !c.acquire(v, true) {
				reject(n, "pointer replacement requires a fresh allocation or a live owner")
				return n
			}
		}
	}
	if base.Errors() != before {
		return n
	}

	var body, drops ir.Nodes
	assign := func(p *ir.Name, v ir.Node) {
		body = append(body, typecheck.Stmt(ir.NewAssignStmt(pos, p, v)))
	}
	save := func(v ir.Node) *ir.Name {
		tmp := typecheck.TempAt(pos, c.fn, v.Type())
		assign(tmp, v)
		return tmp
	}
	// Every right-hand side runs once, before any store. No operand can
	// change the binding of a whole, unaliased local pointer.
	temps := make([]*ir.Name, len(rhs))
	for i, v := range rhs {
		if v.Op() == ir.ONEW {
			v = heapNew(v)
		}
		fn := directTarget(v)
		if c.signals.owner(fn) || c.signals.value(fn) {
			var rollback ir.Nodes
			for j := i - 1; j >= 0; j-- {
				// Names still belong to their original slots. No store has
				// occurred yet, even for a repeated destination.
				if pointer(lhs[j].Type()) && rhs[j].Op() != ir.ONAME && !plainNil(rhs[j]) {
					rollback.Append(freePointer(pos, temps[j]))
				}
			}
			if c.signals.value(fn) {
				var check ir.Node
				temps[i], check = c.singleResultGuard(v.(*ir.CallExpr), fn, rollback)
				body = append(body, check)
			} else {
				temps[i] = typecheck.TempAt(pos, c.fn, v.Type())
				as := typecheck.Stmt(ir.NewAssignStmt(pos, temps[i], v)).(*ir.AssignStmt)
				body = append(body, c.guardAcquisition(as, rollback))
			}
		} else {
			temps[i] = save(v)
		}
	}
	if base.Errors() != before {
		return n
	}
	for _, v := range rhs {
		if p, ok := v.(*ir.Name); ok && pointer(p.Type()) && !dst[p] {
			if _, _, ok := c.move(n, p); !ok {
				return n
			}
			c.guardDrop(p)
			assign(p, ir.NewNilExpr(pos, p.Type()))
		}
	}

	// A repeated destination displaces the preceding store, even when
	// the original generation moved into another operand (as in a swap).
	var retained map[*ir.Name]retainedOwner
	for i, x := range lhs {
		p := x.(*ir.Name)
		if plainResult(p.Type()) {
			assign(p, temps[i])
			continue
		}
		if p.Defn == n {
			c.declare(p)
			c.heap = append(c.heap, p)
		} else if c.pinned[p] && retained[p].slot == nil {
			if retained == nil {
				retained = make(map[*ir.Name]retainedOwner)
			}
			keep := c.deferredSlots[p]
			retained[p] = keep
			drops.Append(keep.displace(n, save(p), maybe[p]))
			// The saved argument follows the displaced value. The
			// incoming loan survives only on edges bypassing this
			// store. A late-bound capture still follows the slot.
			delete(c.pinned, p)
		} else if !moved[p] {
			drops = append(drops, dropPointer(pos, save(p), maybe[p] && c.live[p] == 0))
		}
		if maybe[p] && c.live[p] == 0 {
			c.live[p] = c.restoreDepth(p)
		}
		delete(moved, p)
		if plainNil(rhs[i]) {
			c.trackSlot(p, c.live[p])
			c.guardDrop(p)
			delete(c.live, p)
		}
		assign(p, temps[i])
	}
	body = append(body, drops...)
	if problem := c.signals.verifyReplacement(n, lhs, rhs, body, retained, maybe); problem != "" {
		base.FatalfAt(pos, "ownership: invalid pointer replacement: %s", problem)
	}
	return typecheck.Stmt(ir.NewBlockStmt(pos, append(ir.TakeInit(n), body...)))
}
