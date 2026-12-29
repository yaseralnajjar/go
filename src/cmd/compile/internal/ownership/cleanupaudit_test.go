// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Supply a cleanup sequence independently of the emitter. The first
// owner is captured, the second is conditional, and the final allocation
// belongs to a deferred argument. Exercising each possible returned owner
// checks that we omit only the slot whose obligation left this frame.
func FuzzCleanup(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("test.cleanup", "cleanup")
	ptr := types.NewPtr(types.Types[types.TINT64])
	name := func(s string) *ir.Name {
		n := ir.NewNameAt(pos, pkg.Lookup(s), ptr)
		n.Class = ir.PAUTO
		return n
	}
	x, y, z := name("x"), name("y"), name("z")
	slot, saved := name("slot"), name("saved")
	c := checker{
		heap:          []*ir.Name{x, y, z},
		captureDrops:  map[*ir.Name]*ir.Name{x: slot},
		guarded:       map[*ir.Name]bool{y: true, saved: true},
		deferredDrops: []*ir.Name{saved},
	}
	drop := func(p *ir.Name, bytes int64) *ir.CallExpr {
		return auditRuntimeCall("ownershipFree", p, ir.NewUintptr(pos, bytes))
	}
	guard := func(p *ir.Name, body ir.Node) ir.Node {
		test := ir.NewBinaryExpr(pos, ir.ONE, p, ir.NewNilExpr(pos, ptr))
		return ir.NewIfStmt(pos, test, ir.Nodes{body}, nil)
	}
	hidden := drop(z, 8)
	hidden.SetInit(ir.Nodes{drop(slot, 8)})
	zero := ir.NewNilExpr(pos, ptr)
	zero.SetInit(ir.Nodes{drop(slot, 8)})
	extra := ir.NewIfStmt(pos, ir.NewBinaryExpr(pos, ir.ONE, y, zero), ir.Nodes{drop(y, 8)}, nil)
	late := drop(y, 8)
	late.GoDefer = true
	ops := ir.Nodes{
		drop(slot, 8), guard(y, drop(y, 8)), drop(z, 8), guard(saved, drop(saved, 8)),
		drop(x, 8), drop(y, 8), drop(z, 4), guard(y, drop(saved, 8)), hidden, guard(y, late), extra,
	}
	cases := []struct {
		exit cleanupExit
		want []byte
	}{
		{frameExit(nil), []byte{3, 2, 1, 0}},
		{frameExit(x), []byte{3, 2, 1}},
		{frameExit(y), []byte{3, 2, 0}},
		{frameExit(z), []byte{3, 1, 0}},
		{scopeExit(0), []byte{2, 1, 0}},
		{scopeExit(1), []byte{2, 1}},
		{scopeExit(2), []byte{2}},
		{scopeExit(3), nil},
	}
	for i, tc := range cases {
		f.Add(byte(i), tc.want)
	}
	for i := range ops {
		f.Add(byte(0), []byte{3, 2, byte(i), 0})
		f.Add(byte(4), []byte{2, byte(i), 0})
	}
	f.Fuzz(func(t *testing.T, exit byte, seq []byte) {
		if len(seq) > 10 {
			return
		}
		tc := cases[int(exit)%len(cases)]
		var body ir.Nodes
		for _, i := range seq {
			if int(i) >= len(ops) {
				return
			}
			body = append(body, ops[i])
		}
		if c.checkCleanup(body, tc.exit) != slices.Equal(seq, tc.want) {
			t.Fatalf("exit %d: unexpected verdict for %v, only %v is valid", exit, seq, tc.want)
		}
	})
}

func TestDuplicateCleanupSlot(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("test.duplicatecleanup", "duplicatecleanup")
	ptr := types.NewPtr(types.Types[types.TINT64])
	p := ir.NewNameAt(pos, pkg.Lookup("p"), ptr)
	q := ir.NewNameAt(pos, pkg.Lookup("q"), ptr)
	c := checker{heap: []*ir.Name{p, q}, captureDrops: map[*ir.Name]*ir.Name{p: q}}
	drop := auditRuntimeCall("ownershipFree", q, ir.NewUintptr(pos, 8))
	if c.checkCleanup(ir.Nodes{drop, drop}, frameExit(nil)) || c.checkCleanup(ir.Nodes{drop}, frameExit(p)) || c.checkCleanup(ir.Nodes{drop}, frameExit(q)) {
		t.Fatal("two owners shared one physical drop slot")
	}
}

// The outer owner and any pending deferred arguments stay live on a
// nested exit. The released suffix must not share a physical slot with
// either, even if its individual release instruction looks correct.
func TestCleanupBoundary(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("test.boundary", "boundary")
	ptr := types.NewPtr(types.Types[types.TINT64])
	local := func(s string) *ir.Name {
		p := ir.NewNameAt(pos, pkg.Lookup(s), ptr)
		p.Class = ir.PAUTO
		return p
	}
	outer, inner, saved := local("outer"), local("inner"), local("saved")
	c := checker{heap: []*ir.Name{outer, inner}, deferredDrops: []*ir.Name{saved}, captureDrops: make(map[*ir.Name]*ir.Name)}
	drop := func(p *ir.Name) *ir.CallExpr { return auditRuntimeCall("ownershipFree", p, ir.NewUintptr(pos, 8)) }
	rollback := ir.Nodes{drop(inner), drop(outer)}
	if c.checkCleanup(ir.Nodes{drop(saved), drop(inner), drop(outer)}, frameExit(nil)) {
		t.Fatal("released a pending deferred argument unconditionally")
	}
	c.guarded = map[*ir.Name]bool{saved: true}
	live := ir.NewBinaryExpr(pos, ir.ONE, saved, ir.NewNilExpr(pos, ptr))
	leave := ir.Nodes{ir.NewIfStmt(pos, live, ir.Nodes{drop(saved)}, nil), drop(inner), drop(outer)}
	if !c.checkCleanup(rollback, scopeExit(0)) || c.checkCleanup(rollback, frameExit(nil)) ||
		!c.checkCleanup(leave, frameExit(nil)) || c.checkCleanup(leave, scopeExit(0)) {
		t.Fatal("confused rollback with a frame exit")
	}
	if !c.checkCleanup(ir.Nodes{drop(inner)}, scopeExit(1)) {
		t.Fatal("rejected a disjoint inner release")
	}
	for _, p := range []*ir.Name{outer, saved} {
		c.captureDrops[inner] = p
		if c.checkCleanup(ir.Nodes{drop(p)}, scopeExit(1)) {
			t.Errorf("released retained slot %v on nested exit", p)
		}
	}
	delete(c.captureDrops, inner)
	zero := ir.NewNilExpr(pos, ptr)
	zero.SetInit(ir.Nodes{drop(outer)})
	cond := ir.NewBinaryExpr(pos, ir.ONE, inner, zero)
	guard := ir.NewIfStmt(pos, cond, ir.Nodes{drop(inner)}, nil)
	c.guarded[inner] = true
	if c.checkCleanup(ir.Nodes{guard}, scopeExit(1)) {
		t.Error("accepted an extra release in the nil comparison")
	}
}

// Each byte chooses a physical slot. Emit exactly the instructions
// expected for those bindings, including a deferred argument in slot
// zero. An exiting slot must be distinct from every other live slot,
// even when a return transfers it without emitting a release.
func FuzzCleanupSlots(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("test.cleanupslots", "slots")
	ptr := types.NewPtr(types.Types[types.TINT64])
	const limit = 24
	var owners, slots []*ir.Name
	var drops ir.Nodes
	for i := range limit {
		p := ir.NewNameAt(pos, pkg.LookupNum("p", i), ptr)
		slot := ir.NewNameAt(pos, pkg.LookupNum("slot", i), ptr)
		p.Class, slot.Class = ir.PAUTO, ir.PAUTO
		owners = append(owners, p)
		slots = append(slots, slot)
		drops = append(drops, auditRuntimeCall("ownershipFree", slot, ir.NewUintptr(pos, 8)))
	}
	live := ir.NewBinaryExpr(pos, ir.ONE, slots[0], ir.NewNilExpr(pos, ptr))
	pending := ir.NewIfStmt(pos, live, ir.Nodes{drops[0]}, nil)
	f.Add([]byte{1, 2, 3}, byte(0), true)
	f.Add([]byte{1, 2, 1}, byte(1), true)
	f.Add([]byte{1, 2, 1}, byte(2), false)
	f.Add([]byte{1, 2, 0}, byte(0), false)
	f.Add([]byte{1, 1, 2}, byte(2), false)
	f.Fuzz(func(t *testing.T, ids []byte, index byte, frame bool) {
		n := len(ids)
		if n > limit {
			return
		}
		k := int(index) % (n + 1)
		c := checker{
			heap:          owners[:n],
			deferredDrops: slots[:1],
			guarded:       map[*ir.Name]bool{slots[0]: true},
			captureDrops:  make(map[*ir.Name]*ir.Name),
		}
		var count [limit]int
		count[0] = 1
		for i, id := range ids {
			j := id % limit
			c.captureDrops[owners[i]] = slots[j]
			count[j]++
		}
		var body ir.Nodes
		exit := scopeExit(k)
		if frame {
			exit = frameExit(nil)
			if k < n {
				exit.moved.Add(owners[k])
			}
			body = append(body, pending)
		}
		want := true
		for i := n - 1; i >= exit.first; i-- {
			j := ids[i] % limit
			if count[j] != 1 {
				want = false
			}
			if !frame || i != k {
				body = append(body, drops[j])
			}
		}
		if got := c.checkCleanup(body, exit); got != want {
			t.Fatalf("slots %v, index %d, frame %v: got %v, want %v", ids, k, frame, got, want)
		}
	})
}
