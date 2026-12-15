// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"internal/abi/ownershipabi"
	"math"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

func TestDescendantIntervals(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	id := new(ir.Name)
	id.SetType(types.Types[types.TINT])
	const (
		step  = ownershipabi.ChildOffset
		limit = ownershipabi.MaxWorkerEntry
	)
	for _, tc := range []struct {
		base, count int64
		valid       bool
	}{
		{0, 1, false}, {1, 1, true}, {step - 2, 2, false}, {step - 1, 1, false},
		{step, 1, false}, {step + 1, 4, true}, {3 * step, 1, false}, {3*step + 1, 257, true},
		{limit, 1, true}, {limit - 7, 8, true}, {limit - 7, 9, false}, {limit + 3, 1, false},
		{math.MinInt64, 1, false}, {math.MaxInt64, 1, false},
	} {
		test := ir.NewBinaryExpr(pos, ir.OEQ, id, ir.NewInt(pos, tc.base))
		if tc.count != 1 {
			sub := ir.NewBinaryExpr(pos, ir.OSUB, id, ir.NewInt(pos, tc.base))
			sub.SetType(id.Type())
			key := ir.NewConvExpr(pos, ir.OCONVNOP, types.Types[types.TUINT], sub)
			test = ir.NewBinaryExpr(pos, ir.OLT, key, ir.NewInt(pos, tc.count))
		}
		if workerInterval(test, id, tc.base, tc.count) != tc.valid {
			t.Errorf("base %d, count %d: want valid=%t", tc.base, tc.count, tc.valid)
		}
	}
}

// Walk each chain afresh in the oracle. Any walk of n edges on n
// vertices must have repeated a vertex, including a one-node cycle.
func FuzzChildDepths(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 255})
	f.Add([]byte{1, 2, 3, 1})
	f.Add([]byte{1, 2, 255, 1, 3})
	f.Add([]byte{0})
	f.Fuzz(func(t *testing.T, b []byte) {
		b = b[:min(len(b), 128)]
		nodes := make([]ir.Func, len(b))
		plans := make(map[*ir.Func]childLaunch)
		for i, v := range b {
			if int(v) < len(nodes) {
				stmt := new(ir.GoDeferStmt)
				nodes[i].Body = ir.Nodes{stmt}
				switch (i + int(v)) % 4 {
				case 0:
					nodes[i].Pragma = ir.Noinline
				case 1:
					nodes[i].Body = append(nodes[i].Body, new(ir.ReturnStmt))
				}
				plans[&nodes[i]] = childLaunch{sites: []childSite{{stmt: stmt, target: &ir.Name{Func: &nodes[v]}, tag: int64(v) + 1}}}
			}
		}
		ok := childCounts(plans)
		for i := range b {
			depth := 0
			for j := i; int(b[j]) < len(b); j = int(b[j]) {
				depth++
				if depth == len(b) {
					if ok {
						t.Fatalf("accepted cycle from %d", i)
					}
					return
				}
			}
			if ok {
				var want *ir.Func
				for j := i; int(b[j]) < len(b) && (j+int(b[j]))%4 >= 2; j = int(b[j]) {
					want = &nodes[b[j]]
				}
				got := plans[&nodes[i]].entry
				if (got == nil) != (want == nil) || got != nil && got.Func != want {
					t.Fatalf("node %d: wrong forwarding target", i)
				}
			}
			if got := plans[&nodes[i]].count; ok && got != int64(depth) {
				t.Fatalf("node %d: got depth %d, want %d", i, got, depth)
			}
		}
		if !ok {
			t.Fatal("rejected acyclic graph")
		}
	})
}

// Resolve leaves first, independent of the compiler's depth-first walk.
// A node cannot be resolved until every outgoing edge is accounted for.
func FuzzChildCounts(f *testing.F) {
	f.Add([]byte{1, 2, 3, 255, 3, 255, 255, 255})
	f.Add([]byte{1, 2, 255, 255, 0, 1})
	f.Add([]byte{1, 1, 255, 255})
	for _, n := range []int{30, 31} {
		var b []byte
		for i := range n {
			b = append(b, byte(i+1), byte(i+1))
		}
		f.Add(append(b, 255, 255))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		n := min(len(b)/2, 64)
		nodes := make([]ir.Func, n)
		graph := make(map[*ir.Func]childLaunch)
		for i := range nodes {
			var p childLaunch
			for _, v := range b[i*2 : i*2+2] {
				if int(v) < n {
					p.sites = append(p.sites, childSite{stmt: new(ir.GoDeferStmt), target: &ir.Name{Func: &nodes[v]}, tag: int64(v) + 1})
				}
			}
			if len(p.sites) != 0 {
				graph[&nodes[i]] = p
			}
		}
		ok := childCounts(graph)
		counts := make([]int64, n)
		for pass := 0; pass < n; pass++ {
			changed := false
		next:
			for i := range nodes {
				if counts[i] != 0 {
					continue
				}
				total := int64(1) // include this worker
				for _, v := range b[i*2 : i*2+2] {
					if int(v) >= n {
						continue
					}
					if counts[v] == 0 {
						continue next
					}
					total += counts[v]
				}
				if total > ownershipabi.MaxWorkerID {
					if ok {
						t.Fatalf("accepted %d workers at node %d", total, i)
					}
					return
				}
				counts[i] = total
				changed = true
			}
			if !changed {
				break
			}
		}
		for i, total := range counts {
			if total == 0 {
				if ok {
					t.Fatalf("accepted a cycle reachable from %d", i)
				}
				return
			}
			if got := graph[&nodes[i]].count; ok && got != total-1 {
				t.Fatalf("node %d: got %d descendants, want %d", i, got, total-1)
			}
		}
		if !ok {
			t.Fatal("rejected bounded acyclic graph")
		}
	})
}

func TestChildGuards(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	integer := types.Types[types.TINT]
	param := func() *types.Field { return types.NewField(pos, nil, integer) }
	sig := types.NewSignature(nil, []*types.Field{param(), param()}, []*types.Field{types.NewField(pos, nil, types.Types[types.TBOOL])})
	fn := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipSpawnChild"), sig)
	guard := func(tag, ordinal int64) *ir.IfStmt {
		a, b := ir.NewInt(pos, tag), ir.NewInt(pos, ordinal)
		a.SetType(integer)
		b.SetType(integer)
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, ir.Nodes{a, b})
		call.SetType(types.Types[types.TBOOL])
		return ir.NewIfStmt(pos, call, ir.Nodes{ir.NewReturnStmt(pos, nil)}, nil)
	}
	sites := []childSite{{tag: 4}, {tag: 1}}
	a, b := guard(4, 1), guard(1, 2)
	bad := guard(1, 2)
	bad.Body = nil
	for _, tc := range []struct {
		name string
		body ir.Nodes
		ok   bool
	}{
		{"ordered", ir.Nodes{a, b}, true},
		{"missing", ir.Nodes{a}, false},
		{"duplicate", ir.Nodes{a, b, b}, false},
		{"ordinal", ir.Nodes{a, guard(1, 1)}, false},
		{"wrong target", ir.Nodes{a, guard(4, 2)}, false},
		{"missing cancellation", ir.Nodes{a, bad}, false},
		{"nested", ir.Nodes{a, ir.NewBlockStmt(pos, ir.Nodes{b})}, false},
		{"hidden", ir.Nodes{a, ir.NewBlockStmt(pos, ir.Nodes{b}), b}, false},
	} {
		if validChildGuards(tc.body, sites) != tc.ok {
			t.Errorf("%s: expected valid=%t", tc.name, tc.ok)
		}
	}
}
