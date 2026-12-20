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

// Both arms advance a header before a common read. Compare the graph's
// answer with the two smallest inputs able to reach the join. A check
// against capacity or an unrelated header supplies no length guarantee.
func FuzzCapacityWindow(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("window.length", "window")
	buf := types.NewSlice(types.Types[types.TUINT8])
	s := ir.NewNameAt(pos, pkg.Lookup("s"), buf)
	other := ir.NewNameAt(pos, pkg.Lookup("other"), buf)
	for flags := range 16 {
		f.Add(byte(8), byte(5), byte(4), byte(1), byte(4), byte(flags))
	}
	f.Fuzz(func(t *testing.T, left, right, takeLeft, takeRight, width, flags byte) {
		start, end, read := new(flowPoint), new(flowPoint), new(flowPoint)
		graph := newForwardGraph()
		g := graph.forward
		proof := sliceLengths{advances: make(map[*flowPoint]int64), reads: map[*flowPoint]int64{read: int64(width)}}
		want := true
		arm := func(guard, step, mode byte) {
			test, advance := new(flowPoint), new(flowPoint)
			g.next[start] = append(g.next[start], test)
			op, header := ir.OLEN, s
			if mode&1 != 0 {
				op = ir.OCAP
			}
			if mode&2 != 0 {
				header = other
			}
			limit := ir.NewUnaryExpr(pos, op, header)
			limit.SetType(types.Types[types.TINT])
			cmp := ir.NewBinaryExpr(pos, ir.OGE, limit, ir.NewInt(pos, int64(guard)))
			g.stmt[test] = ir.NewIfStmt(pos, cmp, nil, nil)
			graph.condition(test, cmp, advance, end)
			g.next[advance] = []*flowPoint{read}
			proof.advances[advance] = int64(step)
			minimum := int(guard)
			if op != ir.OLEN || header != s {
				minimum = 0
			}
			if int(step)+int(width) > minimum {
				want = false
			}
		}
		arm(left, takeLeft, flags)
		arm(right, takeRight, flags>>2)
		if (proof.minimum(g, start, s) != nil) != want {
			t.Fatalf("guards (%d,%d), cuts (%d,%d), width %d flags %x: want %v", left, right, takeLeft, takeRight, width, flags, want)
		}
	})
}

// The proof of a minimum length is for one header at one point. It
// cannot justify a different operand, a reversed interval or evaluating
// that operand on another control-flow edge.
func FuzzWindowBounds(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("window.bound", "bound")
	buf := types.NewSlice(types.Types[types.TUINT8])
	s := ir.NewNameAt(pos, pkg.Lookup("s"), buf)
	other := ir.NewNameAt(pos, pkg.Lookup("other"), buf)
	param := types.NewField(pos, nil, buf)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("sum"), types.NewSignature(nil, []*types.Field{param}, nil))
	for flags := range 8 {
		f.Add(int64(1), int64(4), int64(4), byte(1)<<flags)
	}
	f.Add(int64(0), int64(0), int64(0), byte(0))
	f.Add(int64(1), int64(4), int64(3), byte(0))
	f.Add(int64(1), int64(4), int64(4), byte(0))
	f.Fuzz(func(t *testing.T, lo, hi, minimum int64, flags byte) {
		v := ir.NewSliceExpr(pos, ir.OSLICE, s, ir.NewInt(pos, lo), ir.NewInt(pos, hi), nil)
		v.SetType(buf)
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, ir.Nodes{v})
		ret := ir.NewReturnStmt(pos, ir.Nodes{call})
		if flags&1 != 0 {
			v.X = other
		}
		if flags&2 != 0 {
			v.Max = ir.NewInt(pos, hi)
		}
		if flags&4 != 0 {
			v.High = nil
		}
		if flags&8 != 0 {
			call.GoDefer = true
		}
		if flags&16 != 0 {
			ret.Results = append(ret.Results, other)
		}
		init := ir.Nodes{ir.NewAssignStmt(pos, s, other)}
		if flags&32 != 0 {
			v.SetInit(init)
		}
		if flags&64 != 0 {
			call.SetInit(init)
		}
		if flags&128 != 0 {
			ret.SetInit(init)
		}
		markWindowBounds(ret, s, minimum)
		want := flags == 0 && 0 <= lo && lo <= hi && hi <= minimum
		if v.Bounded() != want {
			t.Fatalf("[%d:%d] minimum %d flags %#x: want bounded %t", lo, hi, minimum, flags, want)
		}
	})
}

// Compare the inferred minima at both exits with every possible result
// of a guard on the length and an independent boolean. Include branch
// bodies which immediately rejoin, so the outcome conveys no fact.
func FuzzLengthEdges(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("window.edges", "edges")
	s := ir.NewNameAt(pos, pkg.Lookup("s"), types.NewSlice(types.Types[types.TUINT8]))
	flag := ir.NewNameAt(pos, pkg.Lookup("flag"), types.Types[types.TBOOL])
	for mode := range 64 {
		f.Add(byte(4), byte(mode))
	}
	f.Fuzz(func(t *testing.T, k, mode byte) {
		count := ir.NewUnaryExpr(pos, ir.OLEN, s)
		count.SetType(types.Types[types.TINT])
		var expr ir.Node = ir.NewBinaryExpr(pos, ir.OGE, count, ir.NewInt(pos, int64(k)))
		if mode&1 != 0 {
			expr = ir.NewUnaryExpr(pos, ir.ONOT, expr)
		}
		op := ir.OANDAND
		if mode&2 != 0 {
			op = ir.OOROR
		}
		if mode&4 != 0 {
			expr = ir.NewLogicalExpr(pos, op, flag, expr)
		} else {
			expr = ir.NewLogicalExpr(pos, op, expr, flag)
		}
		if mode&8 != 0 {
			expr = ir.NewUnaryExpr(pos, ir.ONOT, expr)
		}
		if mode&16 != 0 {
			expr = ir.NewUnaryExpr(pos, ir.ONOT, expr)
		}
		g := newForwardGraph()
		yes, no := new(flowPoint), new(flowPoint)
		if mode&32 != 0 {
			no = yes
		}
		entry := g.condition(new(flowPoint), expr, yes, no)
		got := sliceLengths{}.minimum(g.forward, entry, s)
		// Zero and k are the smallest representatives of the two
		// intervals separated by the comparison.
		want := make(map[*flowPoint]int64)
		for _, n := range []int64{0, int64(k)} {
			for _, b := range []bool{false, true} {
				ok := (n >= int64(k)) != (mode&1 != 0)
				if mode&2 != 0 {
					ok = ok || b
				} else {
					ok = ok && b
				}
				if (mode&8 != 0) != (mode&16 != 0) {
					ok = !ok
				}
				exit := no
				if ok {
					exit = yes
				}
				if _, seen := want[exit]; !seen {
					want[exit] = n
				}
			}
		}
		for p, min := range want {
			if n, seen := got[p]; !seen || n != min {
				t.Fatalf("k=%d mode=%#x true exit=%t: minimum (%d,%t), want %d", k, mode, p == yes, n, seen, min)
			}
		}
	})
}

// Compare worklist propagation with the transitive closure of a small
// header graph. Repeated assignments, cycles and independent sources of
// the two facts must give the same answer in either traversal order.
func FuzzCapacityFlow(f *testing.F) {
	initReleaseTestTypes()
	pkg := types.NewPkg("capacity.flow", "flow")
	buf := types.NewSlice(types.Types[types.TUINT8])
	var names [8]*ir.Name
	for i := range names {
		names[i] = ir.NewNameAt(src.NoXPos, pkg.Lookup(string(rune('a'+i))), buf)
	}
	f.Add([]byte{1, 10, 16, 19, 28, 37, 46, 55}, byte(1), byte(2))
	f.Add([]byte{1, 2, 11, 19, 28, 29, 37, 46, 55}, byte(3), byte(0x80))
	f.Add([]byte(nil), byte(0), byte(0))
	f.Fuzz(func(t *testing.T, edges []byte, reads, calls byte) {
		if len(edges) > 64 {
			return
		}
		var reach [8]byte
		for i := range names {
			reach[i] = 1 << i
		}
		for _, edge := range edges {
			reach[edge>>3&7] |= 1 << (edge & 7)
		}
		for k := range names {
			for i := range names {
				if reach[i]&(1<<k) != 0 {
					reach[i] |= reach[k]
				}
			}
		}
		for _, reverse := range []bool{false, true} {
			var flow capacityFlow
			for i, n := range names {
				if reads&(1<<i) != 0 {
					flow.mark(n, capacityUse{observed: true})
				}
				if calls&(1<<i) != 0 {
					flow.mark(n, capacityUse{borrower: n})
				}
			}
			for j := range edges {
				if reverse {
					j = len(edges) - 1 - j
				}
				e := edges[j]
				flow.assign(names[e>>3&7], names[e&7])
			}
			flow.propagate()
			for i, n := range names {
				var from byte
				for j, set := range reach {
					if set&(1<<i) != 0 {
						from |= 1 << j
					}
				}
				got := flow.uses[n]
				if got.observed != (reads&from != 0) || (got.borrower != nil) != (calls&from != 0) {
					t.Fatalf("header %d, reachable from %08b, reads %08b, calls %08b, got %+v", i, from, reads, calls, got)
				}
			}
		}
	})
}
