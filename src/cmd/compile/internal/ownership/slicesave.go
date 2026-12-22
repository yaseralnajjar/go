// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"slices"
)

// A saved view copies a single local header, possibly with new
// bounds. frameViewBinding also recognizes verified view-returning
// helpers. Their separate call audit checks the callee and bounds.
func directSliceView(def *ir.AssignStmt, dst, owner *ir.Name) bool {
	if x, src := frameViewBinding(def); x != dst || src != owner {
		return false
	}
	switch def.Y.Op() {
	case ir.ONAME, ir.OCONVNOP, ir.OSLICE, ir.OSLICE3, ir.OCALLFUNC:
		return true
	}
	return false
}

// A loop may retire the saved generation only when another allocation
// has taken its place. Recognize the entire guard, release, transfer and
// clear before treating them as a single transition in the flow graph.
func refreshSlot(n ir.Node, slots map[*ir.Name]*ir.Name) *ir.Name {
	guard, ok := n.(*ir.IfStmt)
	if !ok || len(guard.Init()) != 0 || len(guard.Body) != 3 || len(guard.Else) != 0 {
		return nil
	}
	slot := sliceRelease(guard.Body[0])
	record := slots[slot]
	if slot == nil || record == nil {
		return nil
	}
	test, ok := guard.Cond.(*ir.BinaryExpr)
	if !ok || test.Op() != ir.ONE || !ir.IsNil(test.Y) || len(test.Init()) != 0 || len(test.Y.Init()) != 0 {
		return nil
	}
	base, ok := test.X.(*ir.SelectorExpr)
	if !ok || base.X != record || base.Op() != ir.ODOT || len(base.Init()) != 0 || base.Selection != record.Type().Field(0) ||
		!types.Identical(base.Type(), base.Selection.Type) {
		return nil
	}
	move, ok := guard.Body[1].(*ir.AssignStmt)
	if !ok || move.Def || len(move.Init()) != 0 || move.X != slot || move.Y != record {
		return nil
	}
	clear, ok := guard.Body[2].(*ir.AssignStmt)
	if !ok || clear.Def || len(clear.Init()) != 0 || clear.X != record || clear.Y != nil {
		return nil
	}
	return slot
}

// One slot has one release obligation. Repeated bindings can refresh
// the same slot at different points, including on disjoint paths.
type sliceSaveGroup struct {
	ir.OwnershipSliceSave
	args    map[*ir.Name]bool
	refresh map[ir.Node]bool
}

// Verify the actual transfers, including the guarded releases on
// exceptional returns. Run on the lowered body and again after escape
// analysis. The check does not consult the source checker's cleanup stack.
func verifySliceSaves(pkg *ir.Package, fn *ir.Func) bool {
	saves := pkg.OwnershipSliceSaves[fn]
	if len(saves) == 0 {
		return false
	}
	g := newForwardGraph()
	owners := make(map[*ir.Name]*ir.Name)
	storage := make(map[*ir.Name]*ir.Name)
	roots := make(map[*ir.Name]*ir.Name)
	slots := make(map[*ir.Name]*ir.Name)
	groups := make(map[*ir.Name]*sliceSaveGroup)
	for arg, b := range saves {
		if arg == nil || arg.Curfn != fn || b.Owner == nil || !view(b.Owner.Type()) || b.Owner.Curfn != fn {
			return false
		}
		if !arg.AutoTemp() {
			def, ok := arg.Defn.(*ir.AssignStmt)
			if !ok || !view(arg.Type()) || !ir.Any(fn, func(n ir.Node) bool { return n == def }) {
				return false
			}
			if !directSliceView(def, arg, b.Owner) {
				return false
			}
		}
		for _, x := range []*ir.Name{b.Record, b.Slot} {
			if x == nil || x.Curfn != fn || !x.AutoTemp() || !x.Type().IsStruct() {
				return false
			}
		}
		if b.Record == b.Slot || !types.Identical(b.Record.Type(), b.Slot.Type()) || owners[b.Slot] != nil || slots[b.Record] != nil {
			return false
		}
		if p := owners[b.Record]; p != nil && p != b.Owner {
			return false
		}
		if old := storage[b.Owner]; old != nil && old != b.Record {
			return false
		}
		group := groups[b.Slot]
		if group == nil {
			group = &sliceSaveGroup{OwnershipSliceSave: b, args: make(map[*ir.Name]bool)}
			groups[b.Slot] = group
		} else if group.Record != b.Record || group.Owner != b.Owner {
			return false
		}
		group.args[arg] = true
		storage[b.Owner] = b.Record
		roots[arg], roots[b.Owner] = b.Owner, b.Owner
		owners[b.Record] = b.Owner
		slots[b.Slot] = b.Record
	}
	// A sibling header can share a record with an earlier reader,
	// even when its own saved slot is empty. Rediscover descendants
	// after lowering and forbid access through any of these aliases
	// once the first saved slot for this owner is released.
	a := fixedAudit{storage: storage, saves: saves}
	a.findViews(fn)
	for v, b := range a.views {
		if roots[v] != nil && roots[v] != b.owner {
			return false
		}
		roots[v] = b.owner
	}
	for x := range roots {
		g.uses[x] = nil
	}
	// Compiler-private records are never operands of ordinary expressions.
	// The append itself refers to its record through OwnershipAppends.
	var invalid func(ir.Node) bool
	invalid = func(n ir.Node) bool {
		if slot := refreshSlot(n, slots); slot != nil {
			group := groups[slot]
			if group.refresh == nil {
				group.refresh = make(map[ir.Node]bool)
			}
			if g.forward.atomic == nil {
				g.forward.atomic = make(map[ir.Node]bool)
			}
			group.refresh[n] = true
			g.forward.atomic[n] = true
			return false
		}
		if sliceRelease(n) != nil {
			return false
		}
		switch x := n.(type) {
		case *ir.Name:
			return slots[x] != nil || owners[x] != nil
		case *ir.SelectorExpr:
			// Frame adoption initializes the two fields separately.
			// The frame audit checks both stores and their position.
			if r, ok := x.X.(*ir.Name); ok && owners[r] != nil && pkg.OwnershipFrameCalls[fn] != nil {
				return false
			}
		case *ir.AssignStmt:
			if dst, ok := x.X.(*ir.Name); ok && (slots[dst] != nil || owners[dst] != nil) {
				return x.Def || len(x.Init()) != 0 || x.Y != nil && (slots[dst] == nil || x.Y != slots[dst])
			}
		}
		return ir.DoChildrenWithHidden(n, invalid)
	}
	if slices.ContainsFunc(fn.Body, invalid) {
		return false
	}
	entry := g.list(fn.Body, new(flowPoint), flowTargets{})
	if !g.valid {
		return false
	}
	for _, b := range groups {
		if b.refresh == nil {
			if len(b.args) != 1 {
				return false
			}
		} else {
			// A separate saved slot or a deferred argument might
			// still refer to a generation retired by this group.
			if len(b.refresh) != len(b.args) {
				return false
			}
			for arg := range b.args {
				if arg.AutoTemp() || a.views[arg].owner != b.Owner {
					return false
				}
			}
			for other, record := range slots {
				if other != b.Slot && record == b.Record {
					return false
				}
			}
			for v, binding := range a.views {
				if binding.owner == b.Owner && !a.validViewFlow(g.forward, entry, v, binding) {
					return false
				}
			}
		}
		if !validSliceSave(pkg, g.forward, entry, b, slots, roots) {
			return false
		}
	}
	return true
}

// Follow one slot at a time. Branches can skip a registration, so
// an empty slot and an occupied slot may reach the same cleanup. Their
// states stay distinct without enumerating combinations of other defers.
func validSliceSave(pkg *ir.Package, f *forwardFlow, entry *flowPoint, b *sliceSaveGroup, slots, roots map[*ir.Name]*ir.Name) bool {
	const (
		unset = iota
		empty
		captured
		held
		released
	)
	type state struct {
		phase int
		live  bool // the current allocation record has been initialized
	}
	def, _ := b.Owner.Defn.(*ir.AssignStmt)
	frame := pkg.OwnershipFrameCalls[b.Owner.Curfn] != nil
	return checkFlowStates(f, entry, state{}, func(p *flowPoint, s state) (state, bool) {
		n := f.stmt[p]
		if s.phase == released || s.phase == captured {
			for _, use := range p.uses {
				if roots[use.root] == b.Owner {
					return s, false
				}
			}
		}
		switch x := n.(type) {
		case *ir.AssignListStmt:
			for _, lhs := range x.Lhs {
				arg, _ := lhs.(*ir.Name)
				if !b.args[arg] {
					continue
				}
				if !arg.AutoTemp() || x.Op() != ir.OAS2 || len(x.Lhs) != len(x.Rhs) || s.phase != empty || !s.live {
					return s, false
				}
				s.phase = captured
			}
		case *ir.AssignStmt:
			dst, _ := x.X.(*ir.Name)
			switch {
			case b.args[dst]:
				// Advancing a retained view does not register another
				// reader or release the generation saved at its binding.
				if cursor := pkg.OwnershipCursors[b.Owner.Curfn][dst]; cursor.Def != nil && x != cursor.Def {
					if s.phase != held || !s.live || cursor.Source != b.Owner || !validCursorStep(dst, x, cursor.Steps[x]) {
						return s, false
					}
					break
				}
				if !dst.AutoTemp() {
					if x != dst.Defn || !s.live || s.phase != empty && !(b.refresh != nil && s.phase == held) {
						return s, false
					}
					s.phase = captured
				}
			case dst == b.Slot:
				if x.Y == nil {
					if s.phase != unset {
						return s, false
					}
					s.phase = empty
				} else {
					if b.refresh != nil || s.phase != captured || !s.live {
						return s, false
					}
					s.phase = held
				}
			case dst == b.Record:
				// A transfer is indivisible. No branch may bypass the copy or
				// enter between it and the store that disarms the old record.
				if s.live {
					if len(p.pred) != 1 || len(f.next[p.pred[0]]) != 1 {
						return s, false
					}
					prev, ok := f.stmt[p.pred[0]].(*ir.AssignStmt)
					if !ok || prev.Y != b.Record {
						return s, false
					}
				} else if frame {
					if def == nil || !slices.Contains(def.Init(), n) {
						return s, false
					}
					s.live = true
				} else {
					if len(p.pred) != 1 {
						return s, false
					}
					prev, ok := f.stmt[p.pred[0]].(*ir.AssignStmt)
					if !ok || prev.X != b.Owner || selfAppend(prev, b.Owner) {
						return s, false
					}
					s.live = true
				}
			case dst == b.Owner:
				if selfAppend(x, b.Owner) {
					call := x.Y.(*ir.CallExpr)
					if !s.live || s.phase == captured || pkg.OwnershipAppends[call] != b.Record || s.phase == held && !call.IsDDD && !pkg.OwnershipRetainedAppends[call] {
						return s, false
					}
				}
			}
			if slots[dst] == b.Record && x.Y != nil {
				if len(f.next[p]) != 1 {
					return s, false
				}
				clear, ok := f.stmt[f.next[p][0]].(*ir.AssignStmt)
				if !ok || clear.X != b.Record || clear.Y != nil || len(f.next[p][0].pred) != 1 {
					return s, false
				}
			}
		case *ir.IfStmt:
			if b.refresh[x] {
				if s.phase != captured || !s.live {
					return s, false
				}
				s.phase = held
				break
			}
			switch sliceRelease(x) {
			case b.Record:
				if !s.live || s.phase == captured {
					return s, false
				}
				s.live = false
			case b.Slot:
				if s.phase != empty && s.phase != held {
					return s, false
				}
				s.phase = released
			}
		}
		if len(f.next[p]) == 0 && (s.live || s.phase == captured || s.phase == held) {
			return s, false
		}
		return s, true
	})
}
