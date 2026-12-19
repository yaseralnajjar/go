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

type walkStep struct {
	node, parent, grand, outer ir.Node
}

// Use the same leaf twice. Each occurrence must be classified relative
// to its own ancestors, even after visiting a hidden operand.
func TestNodeWalk(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	leaf := ir.NewInt(pos, 1)
	base := ir.NewInt(pos, 2)
	hidden := ir.NewInt(pos, 3)
	init := ir.NewAssignStmt(pos, ir.BlankNode, nil)
	idx := ir.NewIndexExpr(pos, base, leaf)
	idx.SetInit(ir.Nodes{init})
	idx.RType = hidden
	root := ir.NewBinaryExpr(pos, ir.OADD, idx, leaf)
	fn := ir.NewBlockStmt(pos, nil)
	want := []walkStep{
		{root, fn, nil, nil},
		{idx, root, fn, nil},
		{init, idx, root, fn},
		{ir.BlankNode, init, idx, root},
		{base, idx, root, fn},
		{leaf, idx, root, fn},
		{hidden, idx, root, fn},
		{leaf, root, fn, nil},
	}
	var got []walkStep
	w := nodeWalk{parent: fn}
	for stop := range len(want) + 1 {
		w.visit = func(n ir.Node) bool {
			got = append(got, walkStep{n, w.parent, w.grand, w.outer})
			return len(got) == stop || w.children(n)
		}
		got = got[:0]
		stopped := w.visit(root)
		count := stop
		if count == 0 {
			count = len(want)
		}
		if stopped != (stop != 0) || !slices.Equal(got, want[:count]) || w.parent != fn || w.grand != nil || w.outer != nil {
			t.Fatalf("stop at %d: visited %d nodes, stopped=%t", stop, len(got), stopped)
		}
	}
}

// Compare with passing ancestors as arguments to a recursive walk.
// Each operation can introduce an initializer, skip a subtree, or
// visit just the subscript of an already accounted-for projection.
func FuzzNodeWalk(f *testing.F) {
	initReleaseTestTypes()
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}, uint8(0))
	f.Add([]byte{2, 6, 10, 14, 1, 3, 5, 7, 6, 6, 6}, uint8(9))
	f.Add([]byte{1, 4, 16, 9, 3, 1, 4}, uint8(2))
	f.Fuzz(func(t *testing.T, ops []byte, stop uint8) {
		if len(ops) > 64 {
			return
		}
		pos := src.NoXPos
		leaf := ir.NewInt(pos, 1)
		var root ir.Node = leaf
		prune := make(map[ir.Node]bool)
		partial := make(map[ir.Node]bool)
		for i, op := range ops {
			x := ir.NewInt(pos, int64(i+2))
			switch op & 3 {
			case 0:
				root = ir.NewBinaryExpr(pos, ir.OADD, root, leaf)
			case 1:
				root = ir.NewUnaryExpr(pos, ir.ONEG, root)
			default:
				idx := ir.NewIndexExpr(pos, leaf, root)
				idx.RType = x
				if op&4 != 0 {
					idx.SetInit(ir.Nodes{ir.NewAssignStmt(pos, ir.BlankNode, leaf)})
				}
				partial[idx] = op&8 != 0
				root = idx
			}
			prune[root] = op&16 != 0
		}
		var want, got []walkStep
		var visit func(ir.Node, ir.Node, ir.Node, ir.Node) bool
		visit = func(n, parent, grand, outer ir.Node) bool {
			want = append(want, walkStep{n, parent, grand, outer})
			if len(want) == int(stop) {
				return true
			}
			if prune[n] {
				return false
			}
			if partial[n] {
				return visit(n.(*ir.IndexExpr).Index, n, parent, nil)
			}
			return ir.DoChildrenWithHidden(n, func(c ir.Node) bool { return visit(c, n, parent, grand) })
		}
		w := nodeWalk{parent: leaf}
		w.visit = func(n ir.Node) bool {
			got = append(got, walkStep{n, w.parent, w.grand, w.outer})
			if len(got) == int(stop) {
				return true
			}
			if prune[n] {
				return false
			}
			if partial[n] {
				return w.subscript(n.(*ir.IndexExpr), w.parent)
			}
			return w.children(n)
		}
		if visit(root, leaf, nil, nil) != w.visit(root) || !slices.Equal(got, want) || w.parent != leaf || w.grand != nil || w.outer != nil {
			t.Fatalf("visited %d nodes, expected %d with the same ancestors", len(got), len(want))
		}
	})
}

// Forward walks put initializers on separate edges. Both directions
// must still visit the hidden runtime type and attribute every use
// to the correct statement when the graph reuses its visitor.
func TestNodeWalkFlow(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("walk.flow", "flow")
	word := types.Types[types.TINT]
	array := types.NewArray(word, 4)
	types.CalcSize(array)
	a := ir.NewNameAt(pos, pkg.Lookup("a"), array)
	i := ir.NewNameAt(pos, pkg.Lookup("i"), word)
	rtype := ir.NewNameAt(pos, pkg.Lookup("rtype"), types.NewPtr(word))
	temp := ir.NewNameAt(pos, pkg.Lookup("temp"), word)
	init := ir.NewAssignStmt(pos, ir.BlankNode, temp)
	idx := ir.NewIndexExpr(pos, a, i)
	idx.SetType(word)
	idx.RType = rtype
	idx.SetInit(ir.Nodes{init})
	for _, forward := range []bool{false, true} {
		g := newForwardGraph()
		if !forward {
			g.forward = nil
		}
		for _, x := range []*ir.Name{a, i, rtype, temp} {
			g.uses[x] = nil
		}
		first, second := new(flowPoint), new(flowPoint)
		g.record(first, idx)
		g.record(second, i)
		g.record(second, nil)
		g.record(second, idx)
		for _, x := range []*ir.Name{a, i, rtype, temp} {
			want := []*flowPoint{first, second}
			if forward && x == temp {
				want = nil
			}
			if !slices.Equal(g.uses[x], want) {
				t.Fatalf("forward=%t: unexpected locations for %v", forward, x)
			}
		}
		if forward {
			for _, p := range []*flowPoint{first, second} {
				list := g.forward.initializers[p]
				if len(list) != 1 || !slices.Equal(list[0].body, ir.Nodes{init}) {
					t.Fatal("initializer recorded at the wrong point")
				}
			}
		}
		if g.point != nil || g.walk.parent != nil || g.walk.grand != nil || g.walk.outer != nil {
			t.Fatal("retained traversal context after record")
		}
	}
}
