// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// The first true guard wins. Interpret the transformed branches after
// appending a continuation to catch accidental sharing of a suffix.
func FuzzLaunchTail(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	typ := types.Types[types.TINT]
	pkg := types.NewPkg("audit.launch", "launch")
	f.Add([]byte{0, 1, 0, 1}, false)
	f.Add([]byte{0, 0}, true)
	f.Add([]byte{1, 1, 1}, false)
	f.Fuzz(func(t *testing.T, guards []byte, invalid bool) {
		if len(guards) > 32 {
			return
		}
		dst := ir.NewNameAt(pos, pkg.Lookup("result"), typ)
		dst.Class = ir.PAUTO
		ret := func(i int) ir.Node {
			x := ir.NewInt(pos, int64(i))
			x.SetType(typ)
			return ir.NewReturnStmt(pos, ir.Nodes{x})
		}
		body := make(ir.Nodes, 0, len(guards)+1)
		want := len(guards)
		for i, v := range guards {
			yes := v&1 != 0
			if yes && want == len(guards) {
				want = i
			}
			cond := ir.NewBool(pos, yes)
			cond.SetType(types.Types[types.TBOOL])
			body = append(body, ir.NewIfStmt(pos, cond, ir.Nodes{ret(i)}, nil))
		}
		body = append(body, ret(len(guards)))
		if invalid {
			body[len(guards)].(*ir.ReturnStmt).SetInit(ir.Nodes{ir.NewBlockStmt(pos, nil)})
		}
		if ok := launchTail(body, typ, nil) != nil; ok == invalid {
			t.Fatalf("admission %t, invalid %t", ok, invalid)
		}
		for _, n := range body[:len(guards)] {
			g := n.(*ir.IfStmt)
			if len(g.Else) != 0 || g.Body[0].Op() != ir.ORETURN {
				t.Fatal("validation rewrote the guard")
			}
		}
		if invalid {
			return
		}
		next := ir.NewBlockStmt(pos, nil)
		lowered := append(launchTail(body, typ, dst), next)
		if len(lowered) != 2 || lowered[1] != next {
			t.Fatal("bad continuation")
		}
		n := lowered[0]
		for n.Op() == ir.OIF {
			g := n.(*ir.IfStmt)
			if len(g.Body) != 1 || len(g.Else) != 1 {
				t.Fatal("bad branch")
			}
			n = g.Else[0]
			if ir.BoolVal(g.Cond) {
				n = g.Body[0]
			}
		}
		save, ok := n.(*ir.AssignStmt)
		if !ok || save.X != dst || ir.Int64Val(save.Y) != int64(want) {
			t.Fatalf("wrong result for %x, want %d", guards, want)
		}
	})
}

// Independently enumerate the invocation tree of a small DAG. A source
// edge counts once for exclusivity, even when it executes many times.
// Costs vary so the limit cannot be implemented by just counting calls.
func FuzzLaunchGraph(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4}, false)
	f.Add([]byte{0, 0, 0}, true)
	f.Add([]byte{3, 3, 3, 3, 3, 3, 3, 3}, false)
	f.Fuzz(func(t *testing.T, code []byte, extra bool) {
		if len(code) == 0 || len(code) > 12 {
			return
		}
		plan := make(launchPlan)
		refs := make(map[*ir.Func]int)
		var order []*ir.Func
		var budget int64
		for i, b := range code {
			fn := new(ir.Func)
			frame := &launchFrame{cost: 1 + int64(b>>2)}
			if i > 0 {
				frame.callees = append(frame.callees, order[i-1])
				if b&1 != 0 {
					frame.callees = append(frame.callees, order[int(b)%i])
				}
				for _, target := range frame.callees {
					refs[target]++
				}
			}
			plan[fn] = frame
			budget += 8 * frame.cost
			order = append(order, fn)
		}
		if extra {
			refs[order[0]]++
		}
		want := make(map[*ir.Func]int64)
		work := []*ir.Func{order[len(order)-1]}
		for len(work) != 0 {
			fn := work[len(work)-1]
			work = work[:len(work)-1]
			want[fn]++
			budget -= plan[fn].cost
			work = append(work, plan[fn].callees...)
		}
		failed, overflow := plan.count(order, refs)
		if (failed != nil) != (extra || budget < 0) || !extra && overflow != (budget < 0) {
			t.Fatalf("graph %x extra %t budget left %d: failed %t overflow %t", code, extra, budget, failed != nil, overflow)
		}
		if failed == nil {
			for i, fn := range order {
				if plan[fn].copies != want[fn] {
					t.Fatalf("node %d: got %d copies, want %d", i, plan[fn].copies, want[fn])
				}
			}
		}
	})
}
