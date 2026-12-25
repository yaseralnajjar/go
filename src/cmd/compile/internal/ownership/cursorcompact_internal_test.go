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

// Compare inferred bounds with all paths through a small compactor.
// Range saves its trip count, even if the input changes. A nil slot
// and a present zero-length buffer have different branch behavior.
func TestCursorCompactionModel(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.compact", "compact")
	word, boolean, text := types.Types[types.TINT], types.Types[types.TBOOL], types.Types[types.TSTRING]
	buf := types.NewSlice(types.Types[types.TUINT8])
	sig := types.NewSignature(nil, nil, nil)
	const ops = 10
	check := func(left, right uint8, reset bool) {
		fn := ir.NewFunc(pos, pos, pkg.Lookup("filter"), sig)
		name := func(s string, typ *types.Type) *ir.Name {
			x := ir.NewNameAt(pos, pkg.Lookup(s), typ)
			x.Curfn, x.Class = fn, ir.PAUTO
			fn.Dcl = append(fn.Dcl, x)
			return x
		}
		src, alt, slot := name("src", text), name("alt", text), name("dst", buf)
		src.Class, alt.Class = ir.PPARAM, ir.PPARAM
		i, n, choice := name("i", word), name("n", word), name("pick", boolean)
		choice.SetAddrtaken(true)
		set := func(dst, src ir.Node) ir.Node { return ir.NewAssignStmt(pos, dst, src) }
		length := func(x ir.Node) ir.Node { l := ir.NewUnaryExpr(pos, ir.OLEN, x); l.SetType(word); return l }
		alloc := func(size ir.Node) ir.Node {
			m := ir.NewMakeExpr(pos, ir.OMAKESLICE, size, nil)
			m.SetType(buf)
			return set(slot, m)
		}
		test := func(op ir.Op) ir.Node {
			e := ir.NewBinaryExpr(pos, op, slot, ir.NewNilExpr(pos, buf))
			e.SetType(boolean)
			return e
		}
		step := func(k uint8) ir.Nodes {
			switch k {
			case 0:
				return nil
			case 1:
				return ir.Nodes{ir.NewAssignOpStmt(pos, ir.OADD, n, indexInt(1))}
			case 2:
				return ir.Nodes{set(n, i)}
			case 3:
				return ir.Nodes{set(n, length(src))}
			case 4:
				return ir.Nodes{set(src, alt)}
			case 5:
				return ir.Nodes{set(slot, ir.NewNilExpr(pos, buf))}
			case 6:
				return ir.Nodes{alloc(length(alt))}
			case 7:
				return ir.Nodes{set(n, indexInt(0))}
			case 8:
				return ir.Nodes{ir.NewAssignOpStmt(pos, ir.OSUB, n, indexInt(1))}
			default:
				return ir.Nodes{set(i, length(src)), set(n, i)}
			}
		}
		access := ir.NewIndexExpr(pos, slot, n)
		access.SetType(buf.Elem())
		window := ir.NewSliceExpr(pos, ir.OSLICE, slot, nil, n, nil)
		window.SetType(buf)
		body := ir.Nodes{ir.NewIfStmt(pos, choice, step(left), step(right))}
		if reset {
			body.Append(ir.NewIfStmt(pos, test(ir.OEQ), ir.Nodes{alloc(length(src))}, nil))
		}
		body.Append(ir.NewIfStmt(pos, test(ir.ONE), ir.Nodes{set(ir.BlankNode, access)}, nil))
		loop := ir.NewRangeStmt(pos, i, nil, length(src), body, false)
		fn.Body = ir.Nodes{set(n, indexInt(0)), alloc(length(src)), loop, set(ir.BlankNode, window)}
		countProofs{windows: make(lengthWindows)}.cursorBounds(fn)
		type state struct{ n, input, capacity int }
		for size := range 7 {
			for other := range 5 {
				states := map[state]bool{{0, size, size}: true}
				for key := range size {
					next := make(map[state]bool)
					for start := range states {
						for _, k := range []uint8{left, right} {
							s := start
							switch k {
							case 1:
								s.n++
							case 2:
								s.n = key
							case 3, 9:
								s.n = s.input
							case 4:
								s.input = other
							case 5:
								s.capacity = -1
							case 6:
								s.capacity = other
							case 7:
								s.n = 0
							case 8:
								s.n--
							}
							if reset && s.capacity < 0 {
								s.capacity = s.input
							}
							if s.capacity >= 0 && (s.n < 0 || s.n >= s.capacity) {
								if access.Bounded() {
									t.Fatalf("(%d, %d, reset %t) unsafe eliminated index at %d of %d, other=%d, state=%+v", left, right, reset, key, size, other, s)
								}
								continue
							}
							next[s] = true
						}
					}
					states = next
				}
				for s := range states {
					if window.Bounded() && (s.n < 0 || s.n > max(0, s.capacity)) {
						t.Fatalf("(%d, %d, reset %t) unsafe eliminated window at size %d, other=%d, state=%+v", left, right, reset, size, other, s)
					}
				}
			}
		}
	}
	for i := range uint8(ops) {
		for j := range uint8(ops) {
			check(i, j, false)
			check(i, j, true)
		}
	}
}
