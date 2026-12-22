// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Evaluate all 256 inputs independently of the compiler's input
// windows. Include both short-circuit edges, reflected offsets,
// narrow signed wraparound and writes before and after the operation.
func FuzzFaultPath(f *testing.F) {
	initReleaseTestTypes()
	for _, k := range []byte{0, 1, 127, 128, 255} {
		for _, flags := range []byte{0, 1, 2, 4, 8, 16, 32, 64, 128, 255} {
			for _, mode := range []byte{0, 1, 2, 3} {
				f.Add(k, byte(127), byte(2), flags, mode)
			}
		}
	}
	pkg := types.NewPkg("fault.path", "path")
	pos := src.NoXPos
	f.Fuzz(func(t *testing.T, k, cut, limit, flags, mode byte) {
		signed, neg, or, early := flags&1 != 0, flags&2 != 0, flags&4 != 0, flags&8 != 0
		shift, crossing := mode&1 != 0, mode&2 != 0
		signed = signed || shift
		word := types.Types[types.TUINT8]
		if signed {
			word = types.Types[types.TINT8]
		}
		param := types.NewField(pos, pkg.Lookup("x"), word)
		fn := ir.NewFunc(pos, pos, pkg.Lookup("work"), types.NewSignature(nil, []*types.Field{param}, nil))
		x := ir.NewNameAt(pos, param.Sym, word)
		x.Class, x.Curfn = ir.PPARAM, fn
		param.Nname = x
		fn.Dcl = []*ir.Name{x}
		num := func(v byte) int64 {
			if signed {
				return int64(int8(v))
			}
			return int64(v)
		}
		lit := func(v byte) ir.Node { return ir.NewBasicLit(pos, word, constant.MakeInt64(num(v))) }
		op := func(op ir.Op, a, b ir.Node) ir.Node {
			v := ir.NewBinaryExpr(pos, op, a, b)
			v.SetType(word)
			if op.IsCmp() {
				v.SetType(types.Types[types.TBOOL])
			}
			return v
		}
		d := ir.NewNameAt(pos, pkg.Lookup("d"), word)
		d.Curfn, d.Class = fn, ir.PAUTO
		fn.Dcl = append(fn.Dcl, d)
		rhs := op(ir.OADD, lit(k), x)
		if neg {
			rhs = op(ir.OSUB, lit(k), x)
		}
		def := ir.NewAssignStmt(pos, d, rhs)
		d.Defn, def.Def = def, true
		join := ir.OANDAND
		if or {
			join = ir.OOROR
		}
		first := op(ir.OLT, x, lit(cut))
		right := lit(limit)
		if crossing {
			right = op(ir.OSUB, x, lit(limit))
		}
		second := op(ir.OGE, d, right)
		test := ir.NewLogicalExpr(pos, join, first, second)
		test.SetType(types.Types[types.TBOOL])
		operation := ir.OMOD
		if shift {
			operation = ir.OLSH
		}
		site := op(operation, lit(1), d)
		as := ir.NewAssignStmt(pos, x, site)
		branch := ir.NewIfStmt(pos, test, ir.Nodes{as}, nil)
		fn.Body = ir.Nodes{def, branch}
		if early {
			branch.Body = ir.Nodes{ir.NewReturnStmt(pos, nil)}
			fn.Body = append(fn.Body, as)
		}
		if flags&16 != 0 {
			fn.Body = append(ir.Nodes{ir.NewAssignStmt(pos, x, lit(0))}, fn.Body...)
		}
		if flags&32 != 0 {
			x.SetAddrtaken(true)
		}
		if flags&64 != 0 {
			fn.Body = append(fn.Body, ir.NewAssignStmt(pos, d, lit(1)))
		}
		if flags&128 != 0 {
			fn.Body = append(fn.Body, ir.NewAssignStmt(pos, x, lit(1)))
		}
		want := false
		for i := range 256 {
			v := byte(i)
			operand := k + v
			if neg {
				operand = k - v
			}
			bound := limit
			if crossing {
				bound = v - limit
			}
			a, b := num(v) < num(cut), num(operand) >= num(bound)
			taken := a && b
			if or {
				taken = a || b
			}
			fails := operand == 0
			if shift {
				fails = int8(operand) < 0
			}
			if taken != early && fails {
				want = true
			}
		}
		// A replaced parameter, retained address or mutable local
		// cannot establish this single-definition proof.
		want = want && flags&(16|32|64) == 0
		if got := conditionalFault(fn) == site; got != want {
			t.Fatalf("k=%d cut=%d limit=%d flags=%#x mode=%d got %v, want %v", k, cut, limit, flags, mode, got, want)
		}
	})
}

// Check full-width endpoints independently with native signed and
// unsigned arithmetic. Include both slopes and changes of order that
// fall between consecutive arguments.
func FuzzInputWindow(f *testing.F) {
	for _, k := range []uint64{0, 1, 1<<63 - 1, 1 << 63, ^uint64(0)} {
		for flags := range byte(8) {
			f.Add(k, ^k, flags)
		}
	}
	f.Fuzz(func(t *testing.T, a, b uint64, flags byte) {
		x := new(ir.Name)
		left := inputOffset{x: x, k: a, neg: flags&1 != 0}
		right := inputOffset{x: x, k: b, neg: flags&2 != 0}
		var sign uint64
		if flags&4 != 0 {
			sign = 1 << 63
		}
		less := func(v uint64) bool {
			l, r := a+v, b+v
			if left.neg {
				l = a - v
			}
			if right.neg {
				r = b - v
			}
			if sign != 0 {
				return int64(l) < int64(r)
			}
			return l < r
		}
		const max = ^uint64(0)
		for first := uint64(0); ; {
			w := inputWindow{first, max, max}
			got := w.compare(left, right, sign, ir.OLT)
			if w.last < first {
				t.Fatalf("inverted window [%d, %d]", first, w.last)
			}
			for _, v := range []uint64{first, first + (w.last-first)/2, w.last} {
				if got != less(v) {
					t.Fatalf("window [%d, %d] gives %v at %d", first, w.last, got, v)
				}
			}
			if w.last == max {
				break
			}
			first = w.last + 1
		}
	})
}
