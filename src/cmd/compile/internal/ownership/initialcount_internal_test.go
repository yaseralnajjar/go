// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"encoding/binary"
	"math"
	"math/big"
	"strings"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

func TestStringByteSummary(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("bytesize.test", "bytesize")
	str, num := types.Types[types.TSTRING], types.Types[types.TINT]
	fields := []*types.Field{types.NewField(pos, pkg.Lookup("s"), str), types.NewField(pos, pkg.Lookup("n"), num)}
	fn := ir.NewFunc(pos, pos, pkg.Lookup("Encode"), types.NewSignature(nil, fields, []*types.Field{types.NewField(pos, nil, str)}))
	fn.DeclareParams(true)
	for _, tc := range []struct {
		name    string
		payload []byte
		valid   bool
	}{
		{"valid", []byte{0, 25, 0}, true},
		{"only empty", []byte{0, 0, 0}, true},
		{"wrong type", []byte{1, 25, 0}, false},
		{"parameter", []byte{2, 25, 0}, false},
		{"overlong", []byte{0, 0x81, 0, 0}, false},
		{"unbounded", append(binary.AppendUvarint([]byte{0}, maxOwnedBytes), 0), false},
		{"missing", []byte{0}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fact, err := readSummary(strings.NewReader(trailer(2, boundedStringResult, tc.payload)), 2)
			ok := err == nil && fact != nil && validRange(fn, *fact)
			if ok != tc.valid {
				t.Fatalf("summary %+v: %v", fact, err)
			}
			if !ok {
				return
			}
			if r := fact.IntRange; !r.StringBytes || r.High != int64(tc.payload[1]) {
				t.Fatalf("bad byte bound %+v", r)
			}
			p := contractProof{target: fn, operand: fn.Dcl[0]}
			if !p.matches(fn, *fact, ir.Nodes{fn.Dcl[0], fn.Dcl[1]}) || p.matches(fn, *fact, ir.Nodes{ir.NewString(pos, "other"), fn.Dcl[1]}) {
				t.Fatal("lost string argument identity")
			}
		})
	}
}

// Exhaust small operand intervals and check the two int overflow
// boundaries independently of the compiler's expression evaluator.
func TestInitialCountBounds(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	word := types.Types[types.TINT]
	x := ir.NewInt(pos, 2)
	y := ir.NewInt(pos, 3)
	x.SetType(word)
	y.SetType(word)
	points := []int64{0, 1, 2, 3, 4, math.MaxInt64 / 2, math.MaxInt64 - 1, math.MaxInt64}
	var intervals []sizeInterval
	for i, a := range points {
		for _, b := range points[i:] {
			intervals = append(intervals, sizeInterval{a, b})
		}
	}
	for _, op := range []ir.Op{ir.OADD, ir.OSUB, ir.OMUL, ir.ODIV} {
		expr := ir.NewBinaryExpr(pos, op, x, y)
		expr.SetType(word)
		for _, a := range intervals {
			for _, b := range intervals {
				got := initialCounts{x: a, y: b}.bounds(expr)
				checkSizeEndpoints(t, op, a, b, got)
			}
		}
	}
}

func checkSizeEndpoints(t *testing.T, op ir.Op, a, b, got sizeInterval) {
	t.Helper()
	var min, max int64
	valid := true
	for _, u := range []int64{a.low, a.high} {
		for _, v := range []int64{b.low, b.high} {
			if op == ir.ODIV && v == 0 {
				valid = false
				continue
			}
			x, y := big.NewInt(u), big.NewInt(v)
			n := new(big.Int)
			switch op {
			case ir.OADD:
				n.Add(x, y)
			case ir.OSUB:
				n.Sub(x, y)
			case ir.OMUL:
				n.Mul(x, y)
			case ir.ODIV:
				n.Quo(x, y)
			}
			if !n.IsInt64() || n.Sign() < 0 {
				valid = false
				continue
			}
			val := n.Int64()
			if u == a.low && v == b.low || val < min {
				min = val
			}
			if val > max {
				max = val
			}
		}
	}
	if valid != (got.high >= 0) || valid && (got.low != min || got.high != max) {
		t.Fatalf("%+v %v %+v: got %+v, want [%d,%d] valid=%t", a, op, b, got, min, max, valid)
	}
}

func TestStringByteGuard(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("length.guard", "guard")
	str := types.Types[types.TSTRING]
	for _, mutation := range []string{"original", "weaker limit", "strictness", "other input", "mutable input", "initializer", "other comparison"} {
		t.Run(mutation, func(t *testing.T) {
			fields := []*types.Field{types.NewField(pos, pkg.Lookup("s"), str), types.NewField(pos, pkg.Lookup("t"), str)}
			fn := ir.NewFunc(pos, pos, pkg.Lookup("encode"), types.NewSignature(nil, fields, nil))
			fn.DeclareParams(true)
			input, other := fn.Dcl[0], fn.Dcl[1]
			length := ir.NewUnaryExpr(pos, ir.OLEN, input)
			cmp := ir.NewBinaryExpr(pos, ir.OGT, length, ir.NewInt(pos, 8))
			fn.Body = ir.Nodes{ir.NewIfStmt(pos, cmp, nil, nil)}
			change := ir.NewAssignStmt(pos, input, other)
			switch mutation {
			case "weaker limit":
				cmp.Y = ir.NewInt(pos, 9)
			case "strictness":
				cmp.SetOp(ir.OGE)
			case "other input":
				length.X = other
			case "mutable input":
				fn.Body.Prepend(change)
			case "initializer":
				length.PtrInit().Append(change)
			case "other comparison":
				cmp.SetOp(ir.OLT)
			}
			r := &ir.OwnershipRange{StringBytes: true, High: 8}
			if matchesStringLimit(fn, cmp, r) != (mutation == "original") {
				t.Fatalf("unexpected guard acceptance for %s", mutation)
			}
		})
	}
}
