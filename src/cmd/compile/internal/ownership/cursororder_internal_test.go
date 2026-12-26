// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"maps"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Enumerate the reachable states of two cursors and a saved copy
// count. Each visit can take either arm or exit. The oracle operates
// on concrete lengths, independently of the compiler's relations.
func FuzzCursorOrder(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.cursororder", "cursororder")
	word := types.Types[types.TINT]
	buf := types.NewSlice(word)
	sig := types.NewSignature(nil, nil, nil)
	const ops = 27
	for i := range uint8(ops) {
		f.Add(i, ops-1-i, uint8(0))
		f.Add(uint8(1), i, uint8(5))
	}
	f.Fuzz(func(t *testing.T, left, right, post uint8) {
		fn := ir.NewFunc(pos, pos, pkg.Lookup("host"), sig)
		name := func(s string, typ *types.Type) *ir.Name {
			n := ir.NewNameAt(pos, pkg.Lookup(s), typ)
			n.Curfn, n.Class = fn, ir.PAUTO
			fn.Dcl = append(fn.Dcl, n)
			return n
		}
		p, q := name("p", buf), name("q", buf)
		p.Class, q.Class = ir.PPARAM, ir.PPARAM
		i, j, n := name("i", word), name("j", word), name("n", word)
		gate := name("gate", types.Types[types.TBOOL])
		gate.SetAddrtaken(true) // independent choice at every test
		set := func(x, y ir.Node) ir.Node { return ir.NewAssignStmt(pos, x, y) }
		length := func(x *ir.Name) ir.Node { v := ir.NewUnaryExpr(pos, ir.OLEN, x); v.SetType(word); return v }
		win := func() *ir.SliceExpr {
			v := ir.NewSliceExpr(pos, ir.OSLICE, p, i, j, nil)
			v.SetType(buf)
			return v
		}
		guard := func(a, b, stmt ir.Node) ir.Node {
			test := ir.NewBinaryExpr(pos, ir.OLT, a, b)
			test.SetType(gate.Type())
			return ir.NewIfStmt(pos, test, ir.Nodes{stmt}, nil)
		}
		var copies []*ir.SliceExpr
		operation := func(k uint8) ir.Node {
			switch k % ops {
			case 0:
				return set(i, indexInt(0))
			case 1, 22, 23, 24:
				v := win()
				copies = append(copies, v)
				cp := ir.NewBinaryExpr(pos, ir.OCOPY, v, q)
				cp.SetType(word)
				switch k % ops {
				case 22:
					return ir.NewAssignOpStmt(pos, ir.OADD, i, cp)
				case 23, 24:
					cp.X, cp.Y = cp.Y, cp.X
					sum := ir.NewBinaryExpr(pos, ir.OADD, i, cp)
					if k%ops == 24 {
						sum.X, sum.Y = sum.Y, sum.X
					}
					sum.SetType(word)
					return set(i, sum)
				}
				return set(n, cp)
			case 2:
				return set(i, j)
			case 3:
				return set(j, i)
			case 4:
				return set(j, length(q))
			case 5:
				return guard(i, length(p), ir.NewAssignOpStmt(pos, ir.OADD, i, n))
			case 6:
				return set(p, q)
			case 7:
				return guard(i, j, ir.NewAssignOpStmt(pos, ir.OADD, i, indexInt(1)))
			case 8:
				return set(i, indexInt(-1))
			case 9:
				return set(n, length(q))
			case 10:
				return set(j, length(p))
			case 11:
				return ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{i, j}, ir.Nodes{j, i})
			case 12:
				return guard(i, j, set(i, n))
			case 13:
				return set(j, indexInt(0))
			case 14:
				diff := ir.NewBinaryExpr(pos, ir.OSUB, length(p), i)
				diff.SetType(word)
				return guard(i, length(p), set(n, diff))
			case 15:
				return guard(length(q), n, set(n, length(q)))
			case 16:
				test := ir.NewBinaryExpr(pos, ir.OEQ, n, indexInt(0))
				test.SetType(gate.Type())
				return ir.NewIfStmt(pos, test, ir.Nodes{set(j, i)}, nil)
			case 17:
				diff := ir.NewBinaryExpr(pos, ir.OSUB, j, i)
				diff.SetType(word)
				return guard(j, length(p), guard(i, j, set(n, diff)))
			case 25, 26:
				x := j
				if k%ops == 26 {
					x = i
				}
				return guard(indexInt(2), x, ir.NewAssignOpStmt(pos, ir.OSUB, x, indexInt(2)))
			case 18, 19:
				diff := ir.NewBinaryExpr(pos, ir.OSUB, j, i)
				diff.SetType(word)
				var slide ir.Node = ir.NewAssignOpStmt(pos, ir.OSUB, j, i)
				if k%ops == 19 {
					slide = set(j, i)
				}
				return guard(diff, length(p), guard(indexInt(0), i, guard(i, j, slide)))
			default:
				diff := ir.NewBinaryExpr(pos, ir.OSUB, j, i)
				diff.SetType(word)
				sum := ir.NewBinaryExpr(pos, ir.OADD, i, n)
				sum.SetType(word)
				if k%ops == 20 {
					return guard(n, diff, set(j, sum))
				}
				return guard(diff, n, set(j, i))
			}
		}
		before, after := win(), win()
		end := ir.NewBinaryExpr(pos, ir.OSUB, j, n)
		end.SetType(word)
		prefix := ir.NewSliceExpr(pos, ir.OSLICE, p, nil, end, nil)
		prefix.SetType(buf)
		middle := ir.NewSliceExpr(pos, ir.OSLICE, p, i, end, nil)
		middle.SetType(buf)
		access := ir.NewIndexExpr(pos, p, i)
		access.SetType(word)
		sub := ir.NewBinaryExpr(pos, ir.OSUB, j, indexInt(2))
		sub.SetType(word)
		behind := ir.NewIndexExpr(pos, p, sub)
		behind.SetType(word)
		arms := ir.NewIfStmt(pos, gate, ir.Nodes{operation(left)}, ir.Nodes{operation(right)})
		loop := ir.NewForStmt(pos, nil, gate, nil, ir.Nodes{arms}, false)
		fn.Body = ir.Nodes{
			set(i, indexInt(0)), set(j, length(p)), set(n, indexInt(0)),
			loop, set(ir.BlankNode, before), operation(post),
			guard(indexInt(2), j, set(ir.BlankNode, behind)), set(ir.BlankNode, prefix), set(ir.BlankNode, middle),
			set(ir.BlankNode, after), set(ir.BlankNode, access),
		}
		counts := countProofs{windows: make(lengthWindows)}
		counts.cursorBounds(fn)
		type state struct{ i, j, n, p int }
		valid := func(s state) bool { return 0 <= s.i && s.i <= s.j && s.j <= s.p }
		for qlen := range 5 {
			step := func(s state, k uint8) (state, bool) {
				switch k % ops {
				case 0:
					s.i = 0
				case 1, 22, 23, 24:
					if !valid(s) {
						return s, false
					}
					if k%ops == 1 {
						s.n = min(s.j-s.i, qlen)
					} else {
						s.i += min(s.j-s.i, qlen)
					}
				case 2:
					s.i = s.j
				case 3:
					s.j = s.i
				case 4:
					s.j = qlen
				case 5:
					if s.i < s.p {
						s.i += s.n
					}
				case 6:
					s.p = qlen
				case 7:
					if s.i < s.j {
						s.i++
					}
				case 8:
					s.i = -1
				case 9:
					s.n = qlen
				case 10:
					s.j = s.p
				case 11:
					s.i, s.j = s.j, s.i
				case 12:
					if s.i < s.j {
						s.i = s.n
					}
				case 13:
					s.j = 0
				case 14:
					if s.i < s.p {
						s.n = s.p - s.i
					}
				case 15:
					s.n = min(qlen, s.n)
				case 16:
					if s.n == 0 {
						s.j = s.i
					}
				case 17:
					if s.j < s.p && s.i < s.j {
						s.n = s.j - s.i
					}
				case 25:
					if s.j > 2 {
						s.j -= 2
					}
				case 26:
					if s.i > 2 {
						s.i -= 2
					}
				case 18, 19:
					if s.j-s.i < s.p && 0 < s.i && s.i < s.j {
						if k%ops == 18 {
							s.j -= s.i
						} else {
							s.j = s.i
						}
					}
				case 20:
					if s.n < s.j-s.i {
						s.j = s.i + s.n
					}
				default:
					if s.j-s.i < s.n {
						s.j = s.i
					}
				}
				return s, true
			}
			work := []state{}
			for plen := range 5 {
				work = append(work, state{0, plen, 0, plen})
			}
			seen := make(map[state]bool)
			for len(work) != 0 {
				s := work[0]
				work = work[1:]
				if seen[s] {
					continue
				}
				seen[s] = true
				if before.Bounded() && !valid(s) {
					t.Fatalf("invalid loop exit %+v, q=%d", s, qlen)
				}
				index := 0
				for arm, k := range []uint8{left, right, post} {
					u, ok := step(s, k)
					if k%ops == 1 || k%ops >= 22 && k%ops <= 24 {
						if !ok && copies[index].Bounded() {
							t.Fatalf("invalid copy %+v, q=%d", s, qlen)
						}
						index++
					}
					if !ok {
						continue
					}
					if arm < 2 {
						work = append(work, u)
						continue
					}
					if behind.Bounded() && u.j > 2 && (u.j-2 < 0 || u.j-2 >= u.p) {
						t.Fatalf("invalid cursor displacement %+v, q=%d", u, qlen)
					}
					if prefix.Bounded() && (u.j-u.n < 0 || u.j-u.n > u.p) {
						t.Fatalf("invalid prefix %+v, q=%d", u, qlen)
					}
					if middle.Bounded() && (u.i < 0 || u.i > u.j-u.n || u.j-u.n > u.p) {
						t.Fatalf("invalid interval %+v, q=%d", u, qlen)
					}
					if after.Bounded() && !valid(u) {
						t.Fatalf("invalid final slice %+v, q=%d", u, qlen)
					}
					if valid(u) && access.Bounded() && (u.i < 0 || u.i >= u.p) {
						t.Fatalf("invalid final index %+v, q=%d", u, qlen)
					}
				}
			}
		}
	})
}

// An empty first interval makes the origin of the second interval
// zero. Its upper bound then applies to the absolute endpoint.
func TestCursorDistanceClosure(t *testing.T) {
	origin, mid, end := new(ir.Name), new(ir.Name), new(ir.Name)
	count, limit := new(ir.Name), new(ir.Name)
	for _, exact := range []bool{false, true} {
		o := cursorOrder{
			{lo: origin, hi: mid, width: count}:                 exact,
			{lo: mid, hi: end, width: limit, kind: cursorLimit}: true,
		}
		o.equal(origin, nil)
		o.equal(count, nil)
		o.closeDistances()
		if o.holds(end, limit, true) != exact {
			t.Errorf("exact = %t, wrong endpoint bound", exact)
		}
	}
}

// A search may report failure even on a nonempty window. A strict
// upper bound alone must not authorize a slice. Every component of
// the relation, including a pending displacement, is a dependency.
func TestRelativeIndex(t *testing.T) {
	initReleaseTestTypes()
	pkg := types.NewPkg("ownership.relativeindex", "relativeindex")
	var a cursorAnalysis
	name := func(s string) *ir.Name {
		x := ir.NewNameAt(src.NoXPos, pkg.Lookup(s), types.Types[types.TINT])
		a.names.Add(x)
		return x
	}
	base, skip, limit := name("base"), name("skip"), name("limit")
	index, dst := name("index"), name("dst")
	for _, changed := range []*ir.Name{nil, base, skip, limit, index} {
		for _, success := range []bool{false, true} {
			o := cursorOrder{{kind: cursorIndex, lo: base, offset: skip, width: index, hi: limit}: false}
			o.add(nil, base, false)
			o.add(nil, skip, false)
			if success {
				o.add(nil, index, false)
			}
			if o.endIndex(dst, base, index) {
				t.Fatal("unconsumed offset")
			}
			if changed != nil {
				// Mutate on just one incoming edge. The replacement
				// is nonnegative but need not obey the search bound.
				in := maps.Clone(o)
				in.forget(changed)
				in.add(nil, changed, false)
				o.meet(in)
			}
			want := success && changed == nil
			if got := a.advanceIndex(o, index, skip); got != want {
				t.Fatalf("changed %v, success %t: advance = %t", changed, success, got)
			}
			if o.endIndex(dst, base, index) != want || o.holds(dst, limit, false) != want {
				t.Fatalf("changed %v, success %t: incorrect end", changed, success)
			}
			if want {
				o.forget(skip)
				if !o.endIndex(base, base, index) || !o.holds(base, limit, false) || o.holds(base, limit, true) || o.endIndex(dst, base, index) {
					t.Fatal("moving the base must permit equality and invalidate the old index")
				}
			}
		}
	}
}
