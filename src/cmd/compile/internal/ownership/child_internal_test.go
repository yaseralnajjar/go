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
				plans[&nodes[i]] = childLaunch{stmt: stmt, target: &ir.Name{Func: &nodes[v]}}
			}
		}
		ok := childDepths(plans)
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
			if got := plans[&nodes[i]].depth; ok && got != int64(depth) {
				t.Fatalf("node %d: got depth %d, want %d", i, got, depth)
			}
		}
		if !ok {
			t.Fatal("rejected acyclic graph")
		}
	})
}
