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

// A cursor's loan covers every suffix of its original interval. The
// audit must reject changes to either the interval or the advance.
func TestCursorAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("cursor.audit", "audit")
	typ := types.NewSlice(types.Types[types.TUINT8])
	for _, change := range []string{"source", "projection", "def", "heap", "address", "count", "prefix bound", "prefix start", "prefix proof", "unbounded", "extra", "tuple", "range", "duplicate", "missing"} {
		t.Run(change, func(t *testing.T) {
			fn := ir.NewFunc(pos, pos, pkg.Lookup("host"), types.NewSignature(nil, nil, nil))
			p := ir.NewNameAt(pos, pkg.Lookup("p"), typ)
			p.Class, p.Curfn = ir.PPARAM, fn
			x := ir.NewNameAt(pos, pkg.Lookup("x"), typ)
			x.Class, x.Curfn = ir.PAUTO, fn
			init := ir.NewSliceExpr(pos, ir.OSLICE3, p, ir.NewInt(pos, 1), ir.NewInt(pos, 5), ir.NewInt(pos, 5))
			def := ir.NewAssignStmt(pos, x, init)
			def.Def, x.Defn = true, def
			n := ir.NewNameAt(pos, pkg.Lookup("n"), types.Types[types.TINT])
			n.Class, n.Curfn = ir.PAUTO, fn
			step := ir.NewBinaryExpr(pos, ir.OADD, n, ir.NewInt(pos, 1))
			step.SetType(n.Type())
			v := ir.NewSliceExpr(pos, ir.OSLICE, x, step, nil, nil)
			switch change {
			case "prefix bound", "prefix start", "prefix proof":
				v.Low, v.High = nil, n
				v.SetType(typ)
			}
			v.SetBounded(true)
			as := ir.NewAssignStmt(pos, x, v)
			fn.Body = ir.Nodes{def, as}
			c := checker{fn: fn, advances: map[*ir.AssignStmt]int64{as: variableAdvance}}
			data := ir.NewPackage(true)
			c.recordCursors(data)
			cursors := data.OwnershipCursors[fn]
			if len(cursors) != 1 || !verifyCursors(fn, cursors) {
				t.Fatal("rejected original cursor")
			}
			switch change {
			case "source":
				init.X = x
			case "projection":
				init.Max = ir.NewInt(pos, 6)
			case "def":
				x.Defn = ir.Copy(def)
			case "heap":
				x.SetEsc(ir.EscHeap)
			case "address":
				x.SetAddrtaken(true)
			case "count":
				step.Y = ir.NewInt(pos, 2)
			case "prefix bound":
				v.High = ir.NewNameAt(pos, pkg.Lookup("other"), n.Type())
			case "prefix start":
				v.Low = ir.NewInt(pos, 1)
			case "prefix proof":
				v.SetBounded(false)
			case "unbounded":
				v.SetBounded(false)
			case "extra":
				fn.Body = append(fn.Body, ir.NewAssignStmt(pos, x, p))
			case "tuple":
				fn.Body = append(fn.Body, ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{x, n}, ir.Nodes{p, n}))
			case "range":
				fn.Body = append(fn.Body, ir.NewRangeStmt(pos, nil, x, p, nil, false))
			case "duplicate":
				fn.Body = append(fn.Body, as)
			case "missing":
				fn.Body = fn.Body[:1]
			}
			if verifyCursors(fn, cursors) {
				t.Fatal("accepted changed cursor")
			}
		})
	}
}

// FuzzLocalCursorLength compares the graph proof with all concrete
// lengths reachable at a join. Each arm can drop a fixed prefix or
// any prefix up to the current length. Also check a fixed-length
// prefix instead of a cut on the right arm. The backedge starts a
// fresh loan or advances the same header again.
func FuzzLocalCursorLength(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("cursor.length", "cursor")
	typ := types.NewSlice(types.Types[types.TUINT8])
	p := ir.NewNameAt(pos, pkg.Lookup("p"), typ)
	p.Class = ir.PPARAM
	v := ir.NewNameAt(pos, pkg.Lookup("v"), typ)
	v.Class = ir.PAUTO
	def := ir.NewAssignStmt(pos, v, p)
	def.Def, v.Defn = true, def
	for _, restart := range []bool{false, true} {
		f.Add(byte(8), byte(1), byte(1), byte(3), restart)
		f.Add(byte(4), byte(0), byte(4), byte(0), restart)
		f.Add(byte(0), byte(0), byte(0), byte(1), restart)
	}
	f.Fuzz(func(t *testing.T, length, left, right, width byte, restart bool) {
		size := int64(length)
		g := newForwardGraph()
		start, fork, a, b, join := new(flowPoint), new(flowPoint), new(flowPoint), new(flowPoint), new(flowPoint)
		g.forward.stmt[start] = def
		g.edge(start, fork)
		g.edge(fork, a)
		g.edge(fork, b)
		g.edge(a, join)
		g.edge(b, join)
		if restart {
			g.edge(join, start)
		} else {
			g.edge(join, fork)
		}
		step := func(n byte) int64 {
			if n == 0 {
				return variableAdvance
			}
			return int64(n)
		}
		proof := sliceLengths{
			origin: def, initial: size,
			advances: map[*flowPoint]int64{a: step(left), b: step(right)},
			reads:    map[*flowPoint]int64{join: int64(width)},
		}

		for _, prefix := range []bool{false, true} {
			if prefix {
				window := ir.NewSliceExpr(pos, ir.OSLICE, v, nil, ir.NewInt(pos, int64(right)), nil)
				window.SetType(typ)
				g.forward.stmt[b] = ir.NewAssignStmt(pos, v, window)
				proof.advances[b] = 0
			}
			// Check the shortest path to failure for each concrete header.
			// A variable step can consume everything, so zero is reachable.
			seen := [256]bool{}
			work := []byte{length}
			safe := true
			for len(work) > 0 && safe {
				n := work[0]
				work = work[1:]
				if seen[n] {
					continue
				}
				seen[n] = true
				for i, cut := range []byte{left, right} {
					if cut > n {
						safe = false
						break
					}
					var next byte
					if i == 1 && prefix {
						next = cut
					} else if cut != 0 {
						next = n - cut
					}
					if next < width {
						safe = false
						break
					}
					if !restart {
						work = append(work, next)
					}
				}
			}
			if ok := proof.minimum(g.forward, start, v) != nil; ok != safe {
				t.Fatalf("length %d, steps %d and %d, prefix %v, width %d, restart %v: accepted %v, want %v", length, left, right, prefix, width, restart, ok, safe)
			}
		}
	})
}

// Each update has two offsets. Moving an element from one side to
// the other preserves length but changes the loan's location.
func TestParameterCursorAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("cursor.parameter", "cursor")
	buf := types.NewSlice(types.Types[types.TUINT8])
	for _, change := range []string{"front", "back", "same length", "prefix", "hidden write", "wrong header", "lost bounds", "removed", "extra"} {
		t.Run(change, func(t *testing.T) {
			arg := types.NewField(pos, pkg.Lookup("s"), buf)
			fn := ir.NewFunc(pos, pos, pkg.Lookup("trim"), types.NewSignature(nil, []*types.Field{arg}, []*types.Field{types.NewField(pos, nil, buf)}))
			s := ir.NewNameAt(pos, arg.Sym, buf)
			s.Class, s.Curfn, arg.Nname = ir.PPARAM, fn, s
			length := ir.NewUnaryExpr(pos, ir.OLEN, s)
			length.SetType(types.Types[types.TINT])
			end := ir.NewBinaryExpr(pos, ir.OSUB, length, ir.NewInt(pos, 2))
			end.SetType(length.Type())
			v := ir.NewSliceExpr(pos, ir.OSLICE, s, ir.NewInt(pos, 1), end, nil)
			v.SetType(buf)
			if change == "prefix" {
				v.Low = nil
				v.High = ir.NewInt(pos, 3)
			}
			v.SetBounded(true)
			as := ir.NewAssignStmt(pos, s, v)
			ret := ir.NewReturnStmt(pos, ir.Nodes{s})
			fn.Body = ir.Nodes{as, ret}
			data := ir.NewPackage(true)
			step, ok := cursorUpdate(as, s)
			if !ok {
				t.Fatal("invalid cursor update")
			}
			c := checker{fn: fn, advances: map[*ir.AssignStmt]int64{as: step}}
			c.recordCursors(data)
			cursors := data.OwnershipCursors[fn]
			if len(cursors) != 1 || !verifyCursors(fn, cursors) || !validDynamicView(fn, ir.OwnershipView{Dynamic: true}) {
				t.Fatal("lost verified parameter cursor")
			}
			if validDynamicView(fn, ir.OwnershipView{Dynamic: true, BoundedTrim: true}) {
				t.Fatal("accepted a stale length promise")
			}
			switch change {
			case "prefix":
				v.High = ir.NewInt(pos, 4)
			case "front":
				v.Low = ir.NewInt(pos, 2)
			case "back":
				end.Y = ir.NewInt(pos, 3)
			case "same length":
				v.Low = ir.NewInt(pos, 2)
				end.Y = ir.NewInt(pos, 1)
			case "hidden write":
				call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
				hidden := ir.NewUnaryExpr(pos, ir.OLEN, s)
				hidden.PtrInit().Append(ir.NewAssignStmt(pos, s, ir.NewNilExpr(pos, buf)))
				call.RType = hidden
				fn.Body = ir.Nodes{as, call, ret}
				if validDynamicView(fn, ir.OwnershipView{Dynamic: true}) || preservesStorage(s, true) {
					t.Fatal("accepted a hidden storage change")
				}
			case "wrong header":
				length.X = ir.NewNameAt(pos, pkg.Lookup("t"), buf)
			case "lost bounds":
				v.SetBounded(false)
			case "removed":
				fn.Body = ir.Nodes{ret}
			case "extra":
				fn.Body = ir.Nodes{as, ir.Copy(as), ret}
			}
			if verifyCursors(fn, cursors) {
				t.Fatal("accepted changed parameter cursor")
			}
		})
	}
}
