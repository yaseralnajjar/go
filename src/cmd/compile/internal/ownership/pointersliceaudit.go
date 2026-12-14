// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Recover the transfer from the lowered assignment. A pointer append is
// valid only as a self-append using the original storage record.
func pointerAppend(fn *ir.Func, as *ir.AssignStmt, record *ir.Name) *ir.Name {
	if fn == nil || record == nil || record.Curfn != fn || !record.AutoTemp() || as == nil || len(as.Init()) != 0 || as.Def {
		return nil
	}
	s, ok := as.X.(*ir.Name)
	call, called := as.Y.(*ir.CallExpr)
	if !ok || s.Curfn != fn || !pointerSlice(s.Type()) || !called || call.Op() != ir.OAPPEND || call.IsDDD ||
		len(call.Init()) != 0 || len(call.Args) != 2 || call.Args[0] != s || !types.Identical(call.Type(), s.Type()) {
		return nil
	}
	p, named := call.Args[1].(*ir.Name)
	if !named || p.Curfn != fn || p.Class != ir.PAUTO || !types.Identical(p.Type(), s.Type().Elem()) ||
		typecheck.Target.OwnershipAppends[call] != record {
		return nil
	}
	return p
}

func clearedPointer(n ir.Node, src *ir.Name) bool {
	as, ok := n.(*ir.AssignStmt)
	return ok && as != nil && src != nil && as.X == src && as.Y != nil && ir.IsNil(as.Y) && len(as.Init()) == 0
}

// A replacement takes a fresh result, a moved slot or the success edge
// of a fallible factory. For the latter, reconstruct the acquisition
// and its guard from the unique predecessors of the store.
func checkedPointerStore(fn *ir.Func, f *forwardFlow, p *flowPoint, next ir.Node, storage map[*ir.Name]*ir.Name) bool {
	call := f.stmt[p].(*ir.CallExpr)
	a := call.Args
	if len(call.Init()) != 0 || len(a) != 4 {
		return false
	}
	s, ok := a[0].(*ir.Name)
	if !ok || storage[s] == nil || !pointerSlice(s.Type()) || a[1].Type() != types.Types[types.TINT] ||
		!types.Identical(a[2].Type(), s.Type().Elem()) || bound(a[3], -1) != s.Type().Elem().Elem().Size() {
		return false
	}
	if src, ok := a[2].(*ir.Name); ok {
		if src.Curfn != fn || src.Class != ir.PAUTO {
			return false
		}
		if clearedPointer(next, src) {
			return true
		}
		if !src.AutoTemp() || len(p.pred) != 1 || len(p.pred[0].pred) != 1 {
			return false
		}
		guard := p.pred[0]
		as, ok := f.stmt[guard.pred[0]].(*ir.AssignStmt)
		return ok && as.X == src && checkedAcquisition(ir.NewBlockStmt(as.Pos(), ir.Nodes{as, f.stmt[guard]}))
	}
	if borrowRuntimeCall(a[2]) == "ownershipAlloc" {
		args := a[2].(*ir.CallExpr).Args
		return len(args) == 1 && bound(args[0], -1) == s.Type().Elem().Elem().Size()
	}
	return directTarget(a[2]) != nil && relaySource(a[2]) == nil
}

// Reconstruct the lexical drop order from the lowered control flow. The
// pointer array and its elements form a single obligation at every join.
// Verify each paired operation without relying on the emitter's heap list.
func verifyPointerSlices(fn *ir.Func, storage map[*ir.Name]*ir.Name) string {
	var records map[*ir.Name]*ir.Name
	for x, record := range storage {
		if !pointerSlice(x.Type()) {
			continue
		}
		if record == nil || records[record] != nil || record.Curfn != fn || !record.AutoTemp() {
			return "invalid backing record"
		}
		if records == nil {
			records = make(map[*ir.Name]*ir.Name)
		}
		records[record] = x
	}
	if len(records) == 0 {
		return ""
	}
	f := forwardFlow{stmt: make(map[*flowPoint]ir.Node), next: make(map[*flowPoint][]*flowPoint)}
	g := flowGraph{valid: true, uses: make(map[*ir.Name][]*flowPoint), forward: &f}
	for _, s := range records {
		g.uses[s] = nil
	}
	entry := g.list(fn.Body, new(flowPoint), flowTargets{})
	if !g.valid {
		return "unknown control flow"
	}
	parent := make(map[*ir.Name]*ir.Name)
	// Pairs must be adjacent and have no alternative way to enter their
	// second operation. Each release drains elements before the array.
	following := func(p *flowPoint) ir.Node {
		if len(f.next[p]) == 1 && len(f.next[p][0].pred) == 1 {
			return f.stmt[f.next[p][0]]
		}
		return nil
	}
	type state struct{ top *ir.Name }
	return verifyObligations(&f, entry, "outstanding pointer slice at exit", func(p *flowPoint, live *state) string {
		node := f.stmt[p]
		if as, ok := node.(*ir.AssignStmt); ok {
			s, _ := as.X.(*ir.Name)
			if record := storage[s]; record != nil && records[record] == s {

				if as.Y == nil {
					next, _ := following(p).(*ir.AssignStmt)
					if _, seen := parent[s]; seen || next == nil || next.X != record || next.Y != nil || len(next.Init()) != 0 {
						return "invalid acquisition"
					}
					parent[s] = live.top
					live.top = s
				} else {
					src := pointerAppend(fn, as, record)
					if !clearedPointer(following(p), src) {
						return "invalid append transfer"
					}
				}
			}
		}
		for _, use := range p.uses {
			for s := live.top; s != use.root; s = parent[s] {
				if s == nil {
					return "use outside lifetime"
				}
			}
		}
		if node == nil {
			return ""
		}
		switch borrowRuntimeCall(node) {
		case "ownershipReplacePointer":
			if !checkedPointerStore(fn, &f, p, following(p), storage) {
				return "invalid pointer replacement"
			}
		case "ownershipDropPointers":
			args := node.(*ir.CallExpr).Args
			s := live.top
			next := following(p)
			if s == nil || len(args) != 2 || args[0] != s || bound(args[1], -1) != s.Type().Elem().Elem().Size() || len(node.Init()) != 0 ||
				next == nil || sliceRelease(next) != storage[s] {
				return "invalid element release"
			}
			live.top = parent[s]
		}
		if record := sliceRelease(node); records[record] != nil {
			if len(p.pred) != 1 || borrowRuntimeCall(f.stmt[p.pred[0]]) != "ownershipDropPointers" {
				return "unpaired backing release"
			}
		}
		return ""
	})
}
