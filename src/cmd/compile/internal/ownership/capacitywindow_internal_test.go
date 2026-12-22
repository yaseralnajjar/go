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

// A high bound proved independent of spare capacity must fit within
// len(p) whenever it is nonnegative. Changing only cap(p) cannot turn
// a rejected operation into a legal one.
func FuzzVisibleBytes(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("capacity.bytes", "bytes")
	buf := types.NewSlice(types.Types[types.TUINT8])
	x := ir.NewNameAt(pos, pkg.Lookup("p"), buf)
	x.Class = ir.PPARAM
	y := ir.NewNameAt(pos, pkg.Lookup("q"), buf)
	y.Class = ir.PPARAM
	size := func(op ir.Op, name *ir.Name) ir.Node {
		v := ir.NewUnaryExpr(pos, op, name)
		v.SetType(types.Types[types.TINT])
		return v
	}
	for mode := range byte(8) {
		f.Add(mode, int64(3), int64(7), int64(1))
		f.Add(mode, int64(0), int64(16), int64(0))
		f.Add(mode, int64(0), int64(0), int64(-1))
		f.Add(mode, int64(1<<63-1), int64(0), int64(1<<63-1))
	}
	f.Fuzz(func(t *testing.T, mode byte, a, b, k int64) {
		if a < 0 || b < 0 {
			return
		}
		length, capacity := min(a, b), max(a, b)
		var high ir.Node
		value := length
		want := false
		switch mode % 8 {
		case 0:
			want = true
		case 1:
			high = size(ir.OLEN, x)
			want = true
		case 2:
			high = ir.NewBinaryExpr(pos, ir.OSUB, size(ir.OLEN, x), ir.NewInt(pos, k))
			value = length - k
			want = k >= 0
		case 3:
			high = ir.NewBinaryExpr(pos, ir.OSUB, size(ir.OLEN, y), ir.NewInt(pos, k))
			value = b - k
		case 4:
			high = ir.NewBinaryExpr(pos, ir.OADD, size(ir.OLEN, x), ir.NewInt(pos, k))
			value = length + k
		case 5:
			high = size(ir.OCAP, x)
			value = capacity
		case 6:
			high = ir.NewInt(pos, k)
			want = k == 0
			value = k
		case 7:
			high = ir.NewBinaryExpr(pos, ir.OSUB, size(ir.OCAP, x), ir.NewInt(pos, k))
			value = capacity - k
		}
		view := ir.NewSliceExpr(pos, ir.OSLICE, x, nil, high, nil)
		if got := lengthWindows(nil).withinLength(view); got != want || got && value > length {
			t.Fatalf("mode %d, len %d, cap %d, k %d: withinLength = %t", mode, length, capacity, k, got)
		}
		var windows capacityWindows
		copy := ir.NewConvExpr(pos, ir.OBYTES2STR, types.Types[types.TSTRING], view)
		ok := windows.borrow(capacityProofs{}, x, view, copy)
		// A positive constant upper bound still needs a separate length proof.
		n, tracked := windows.reads[view]
		if ok != (want || mode%8 == 6 && k >= 0) || tracked != (ok && !want) || tracked && n != k {
			t.Fatalf("mode %d, k %d: borrow = %t, proof = %d, tracked = %t", mode, k, ok, n, tracked)
		}
		if windows.borrow(capacityProofs{}, x, view, ir.NewConvExpr(pos, ir.OCONVNOP, buf, view)) {
			t.Fatal("slice conversion could expose capacity")
		}
	})
}

// A length fact about an old header cannot cross a fresh definition.
// Compare against the shortest new slice that reaches the read. Even
// when make reserves a larger capacity, only its length counts.
func FuzzLocalWindowLength(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("window.local", "local")
	buf := types.NewSlice(types.Types[types.TUINT8])
	s := ir.NewNameAt(pos, pkg.Lookup("s"), buf)
	size := ir.NewNameAt(pos, pkg.Lookup("size"), types.Types[types.TINT])
	for mode := range 8 {
		f.Add(byte(8), byte(2), byte(3), byte(mode))
		f.Add(byte(1), byte(2), byte(2), byte(mode))
	}
	f.Fuzz(func(t *testing.T, prior, minimum, width, mode byte) {
		g := newForwardGraph()
		start, def, test, read, end := new(flowPoint), new(flowPoint), new(flowPoint), new(flowPoint), new(flowPoint)
		guard := func(p *flowPoint, n byte, yes, no *flowPoint) {
			count := ir.NewUnaryExpr(pos, ir.OLEN, s)
			count.SetType(types.Types[types.TINT])
			cmp := ir.NewBinaryExpr(pos, ir.OGE, count, ir.NewInt(pos, int64(n)))
			g.condition(p, cmp, yes, no)
		}
		guard(start, prior, def, end)
		var length ir.Node = size
		shortest := byte(0)
		if mode&1 != 0 {
			shortest = minimum
			length = ir.NewInt(pos, int64(shortest))
		}
		mk := ir.NewMakeExpr(pos, ir.OMAKESLICE, length, ir.NewInt(pos, 256))
		mk.SetType(buf)
		as := ir.NewAssignStmt(pos, s, mk)
		as.Def = true
		g.forward.stmt[def] = as
		g.edge(def, test)
		if mode&2 != 0 {
			guard(test, minimum, read, end)
			shortest = minimum
		} else {
			g.edge(test, read)
		}
		if mode&4 != 0 {
			g.edge(read, start)
		}
		proof := sliceLengths{origin: as, advances: make(map[*flowPoint]int64), reads: map[*flowPoint]int64{read: int64(width)}}
		if (proof.minimum(g.forward, start, s) != nil) != (width <= shortest) {
			t.Fatalf("prior=%d minimum=%d width=%d mode=%d: shortest=%d", prior, minimum, width, mode, shortest)
		}
	})
}

// Compare every accepted graph with concrete Go slices. On each path
// the program takes a prefix, optionally clips capacity, and then
// restores a prefix at the join. A backedge can revisit either arm.
func FuzzRestoredPrefix(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("window.restore", "restore")
	buf := types.NewSlice(types.Types[types.TUINT8])
	s := ir.NewNameAt(pos, pkg.Lookup("s"), buf)
	s.Class = ir.PPARAM
	for flags := range 8 {
		f.Add(byte(8), byte(1), byte(4), byte(7), byte(6), byte(flags))
		f.Add(byte(2), byte(0), byte(2), byte(2), byte(3), byte(flags))
	}
	f.Fuzz(func(t *testing.T, size, left, right, restore, read, flags byte) {
		g := newForwardGraph()
		entry, fork, join, use := new(flowPoint), new(flowPoint), new(flowPoint), new(flowPoint)
		proof := sliceLengths{
			advances: make(map[*flowPoint]int64),
			after:    map[*flowPoint]int64{entry: int64(size)},
			reads:    map[*flowPoint]int64{use: int64(read)},
		}
		g.edge(entry, fork)
		prefix := func(p *flowPoint, k byte) {
			v := ir.NewSliceExpr(pos, ir.OSLICE, s, nil, ir.NewInt(pos, int64(k)), nil)
			v.SetType(buf)
			g.forward.stmt[p] = ir.NewAssignStmt(pos, s, v)
			proof.advances[p] = 0
		}
		data := make([]byte, size)
		safe := true
		for arm, count := range []byte{left, right} {
			p := new(flowPoint)
			g.edge(fork, p)
			prefix(p, count)
			clip := flags&(1<<arm) != 0
			if clip {
				length := func() ir.Node { return ir.NewUnaryExpr(pos, ir.OLEN, s) }
				v := ir.NewSliceExpr(pos, ir.OSLICE3, s, nil, length(), length())
				v.SetType(buf)
				q := new(flowPoint)
				g.forward.stmt[q] = ir.NewAssignStmt(pos, s, v)
				proof.advances[q] = 0
				g.edge(p, q)
				p = q
			}
			g.edge(p, join)
			if int(count) > cap(data) {
				safe = false
				continue
			}
			x := data[:count]
			if clip {
				x = x[:len(x):len(x)]
			}
			if int(restore) > cap(x) {
				safe = false
				continue
			}
			x = x[:restore]
			if int(read) > len(x) || flags&4 != 0 && (int(left) > cap(x) || int(right) > cap(x)) {
				safe = false
			}
		}
		prefix(join, restore)
		g.edge(join, use)
		if flags&4 != 0 {
			g.edge(use, fork)
		}
		if got := proof.minimum(g.forward, entry, s) != nil; got != safe {
			t.Fatalf("len=%d left=%d right=%d restore=%d read=%d flags=%d: accepted=%t want %t", size, left, right, restore, read, flags, got, safe)
		}
	})
}
