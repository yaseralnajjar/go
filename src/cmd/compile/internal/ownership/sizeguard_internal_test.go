// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"math"
	"math/bits"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

func sizeGuardFixture(width int64, one bool) (*ir.MakeExpr, *ir.IfStmt) {
	pos := src.NoXPos
	pkg := types.NewPkg("slice.size.guard", "guard")
	name := func(sym string) *ir.Name {
		p := ir.NewNameAt(pos, pkg.Lookup(sym), types.Types[types.TINT])
		p.Class = ir.PAUTO
		return p
	}
	n, k := name("n"), name("k")
	if one {
		k = n
	}
	elem := types.NewArray(types.Types[types.TUINT8], width)
	types.CalcSize(elem)
	m := ir.NewMakeExpr(pos, ir.OMAKESLICE, n, k)
	m.SetType(types.NewSlice(elem))
	cond := typecheck.Expr(invalidSize(m, n, k))
	return m, ir.NewIfStmt(pos, cond, ir.Nodes{ir.NewReturnStmt(pos, nil)}, nil)
}

func TestSliceSizeGuardAudit(t *testing.T) {
	initReleaseTestTypes()
	for _, tc := range []string{"valid", "length", "capacity", "short", "width", "hidden", "edge", "fallthrough", "swapped", "direction", "conjunction", "alias"} {
		t.Run(tc, func(t *testing.T) {
			m, g := sizeGuardFixture(8, false)
			pair := g.Cond.(*ir.LogicalExpr)
			bytes, short := pair.X.(*ir.BinaryExpr), pair.Y.(*ir.BinaryExpr)
			ret := g.Body[0]
			switch tc {
			case "length":
				short.X = short.Y
			case "capacity":
				bytes.X = short.X
			case "short":
				g.Cond = bytes
			case "width":
				m.SetType(types.NewSlice(types.Types[types.TINT16]))
			case "hidden":
				bytes.SetInit(ir.Nodes{ret})
			case "edge":
				g.Else = ir.Nodes{ret}
			case "fallthrough":
				g.Body = nil
			case "swapped":
				short.X, short.Y = short.Y, short.X
			case "direction":
				bytes.SetOp(ir.OLT)
			case "conjunction":
				pair.SetOp(ir.OANDAND)
			case "alias":
				m.Len.(*ir.Name).SetAddrtaken(true)
			}
			if got := verifiedSizeGuard(g, m); got != (tc == "valid") {
				t.Fatalf("accepted = %v", got)
			}
		})
	}
}

// Evaluate the generated comparisons without allocating memory. Compare
// against a full-width product, including the first byte beyond maxAlloc.
func FuzzSliceSizeGuard(f *testing.F) {
	initReleaseTestTypes()
	for _, k := range []int64{-1, 0, 1, 1 << 45, 1<<45 + 1, math.MinInt64, math.MaxInt64} {
		f.Add(int64(0), k, byte(7), false)
		f.Add(k, k, byte(7), true)
	}
	f.Fuzz(func(t *testing.T, n, k int64, b byte, one bool) {
		width := int64(b%128) + 1
		if one {
			k = n
		}
		m, g := sizeGuardFixture(width, one)
		if !verifiedSizeGuard(g, m) {
			t.Fatal("guard failed verification")
		}
		value := func(v ir.Node) uint64 {
			if v.Op() == ir.OLITERAL {
				return ir.Uint64Val(v)
			}
			switch v.(*ir.ConvExpr).X {
			case m.Len:
				return uint64(n)
			case m.Cap:
				return uint64(k)
			}
			t.Fatal("unbound input")
			return 0
		}
		greater := func(v ir.Node) bool {
			op := v.(*ir.BinaryExpr)
			return value(op.X) > value(op.Y)
		}
		var bad bool
		if one {
			bad = greater(g.Cond)
		} else {
			pair := g.Cond.(*ir.LogicalExpr)
			bad = greater(pair.X) || greater(pair.Y)
		}
		hi, lo := bits.Mul64(uint64(k), uint64(width))
		if want := n < 0 || k < n || hi != 0 || lo > 1<<48; bad != want {
			t.Fatalf("len=%d cap=%d width=%d: invalid=%v, want %v", n, k, width, bad, want)
		}
	})
}
