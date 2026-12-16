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
	field := func(t *types.Type) *types.Field { return types.NewField(pos, nil, t) }
	sig := types.NewSignature(nil, []*types.Field{field(ptr), field(types.Types[types.TUINTPTR])}, nil)
	free := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipFree"), sig)
	drop := func(p *ir.Name, bytes int64) *ir.CallExpr {
		return ir.NewCallExpr(pos, ir.OCALLFUNC, free.Nname, ir.Nodes{p, ir.NewUintptr(pos, bytes)})
	}
	guard := func(p *ir.Name, body ir.Node) ir.Node {
		test := ir.NewBinaryExpr(pos, ir.ONE, p, ir.NewNilExpr(pos, ptr))
		return ir.NewIfStmt(pos, test, ir.Nodes{body}, nil)
	}
	hidden := drop(z, 8)
	hidden.SetInit(ir.Nodes{drop(slot, 8)})
	late := drop(y, 8)
	late.GoDefer = true
	ops := ir.Nodes{
		drop(slot, 8), guard(y, drop(y, 8)), drop(z, 8), guard(saved, drop(saved, 8)),
		drop(x, 8), drop(y, 8), drop(z, 4), guard(y, drop(saved, 8)), hidden, guard(y, late),
	}
	cases := []struct {
		from int
		move ir.Node
		want []byte
	}{
		{0, nil, []byte{3, 2, 1, 0}},
		{0, x, []byte{3, 2, 1}},
		{0, y, []byte{3, 2, 0}},
		{0, z, []byte{3, 1, 0}},
		{1, nil, []byte{2, 1}},
		{2, nil, []byte{2}},
		{3, nil, nil},
	}
	for i, tc := range cases {
		f.Add(byte(i), tc.want)
	}
	for i := range ops {
		f.Add(byte(0), []byte{3, 2, byte(i), 0})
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
		if c.checkCleanup(body, tc.from, tc.move) != slices.Equal(seq, tc.want) {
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
	free := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipFree"), types.NewSignature(nil, []*types.Field{
		types.NewField(pos, nil, ptr), types.NewField(pos, nil, types.Types[types.TUINTPTR]),
	}, nil))
	drop := ir.NewCallExpr(pos, ir.OCALLFUNC, free.Nname, ir.Nodes{q, ir.NewUintptr(pos, 8)})
	if c.checkCleanup(ir.Nodes{drop, drop}, 0, nil) || c.checkCleanup(ir.Nodes{drop}, 0, p) || c.checkCleanup(ir.Nodes{drop}, 0, q) {
		t.Fatal("two owners shared one physical drop slot")
	}
}
