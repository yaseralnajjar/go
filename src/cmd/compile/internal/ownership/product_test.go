// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"math"
	"strings"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

func TestProductSummary(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("product.test", "product")
	str, num := types.Types[types.TSTRING], types.Types[types.TINT]
	fields := []*types.Field{types.NewField(pos, pkg.Lookup("text"), str), types.NewField(pos, pkg.Lookup("count"), num)}
	fn := ir.NewFunc(pos, pos, pkg.Lookup("Repeat"), types.NewSignature(nil, fields, []*types.Field{types.NewField(pos, nil, str)}))
	fn.DeclareParams(true)
	for _, tc := range []struct {
		name    string
		payload []byte
	}{
		{"valid", []byte{1, 0, 0}},
		{"same", []byte{1, 1, 0}},
		{"swapped", []byte{0, 1, 0}},
		{"count out of range", []byte{2, 0, 0}},
		{"text out of range", []byte{1, 2, 0}},
		{"missing text", []byte{1}},
		{"overlong count", []byte{0x81, 0, 0, 0}},
		{"overlong text", []byte{1, 0x80, 0, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := trailer(2, productStringResult, tc.payload)
			fact, err := readSummary(strings.NewReader(wire), 2)
			ok := err == nil && fact != nil && validRange(fn, *fact)
			if ok != (tc.name == "valid") {
				t.Fatalf("summary %+v: %v", fact, err)
			}
			if !ok {
				return
			}
			s, n := fn.Dcl[0], fn.Dcl[1]
			proof := contractProof{target: fn, text: s, operand: n}
			if !proof.matches(fn, *fact, ir.Nodes{s, n}) || proof.matches(fn, *fact, ir.Nodes{s, ir.NewInt(pos, 1)}) ||
				proof.matches(fn, *fact, ir.Nodes{ir.NewString(pos, "other"), n}) || proof.matches(fn, *fact, ir.Nodes{n, s}) {
				t.Fatal("lost identity of product operands")
			}
		})
	}
}

func TestProductGuard(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("guard.test", "guard")
	for _, mutation := range []string{"valid", "shorter numerator", "wrong test", "other length", "wrong count", "zero divisor", "side effect", "reassigned", "changed string"} {
		t.Run(mutation, func(t *testing.T) {
			field := func(name string, k types.Kind) *types.Field {
				return types.NewField(pos, pkg.Lookup(name), types.Types[k])
			}
			params := []*types.Field{field("s", types.TSTRING), field("t", types.TSTRING), field("n", types.TINT), field("m", types.TINT)}
			fn := ir.NewFunc(pos, pos, pkg.Lookup("repeat"), types.NewSignature(nil, params, nil))
			fn.DeclareParams(true)
			s, other, n, m := fn.Dcl[0], fn.Dcl[1], fn.Dcl[2], fn.Dcl[3]
			zero := ir.NewInt(pos, 0)
			length := ir.NewUnaryExpr(pos, ir.OLEN, s)
			divisor := ir.NewUnaryExpr(pos, ir.OLEN, s)
			div := ir.NewBinaryExpr(pos, ir.ODIV, ir.NewInt(pos, math.MaxInt64), divisor)
			negative := ir.NewBinaryExpr(pos, ir.OLT, n, zero)
			nonempty := ir.NewBinaryExpr(pos, ir.OGT, length, zero)
			excess := ir.NewBinaryExpr(pos, ir.OGT, n, div)
			both := ir.NewLogicalExpr(pos, ir.OANDAND, nonempty, excess)
			cond := ir.NewLogicalExpr(pos, ir.OOROR, negative, both)
			fn.Body = ir.Nodes{ir.NewIfStmt(pos, cond, nil, nil)}
			switch mutation {
			case "shorter numerator":
				div.X = ir.NewInt(pos, math.MaxInt64-1)
			case "wrong test":
				both.SetOp(ir.OOROR)
			case "other length":
				divisor.X = other
			case "wrong count":
				excess.X = m
			case "zero divisor":
				nonempty.SetOp(ir.OGE)
			case "side effect":
				length.SetInit(ir.Nodes{ir.NewAssignStmt(pos, m, zero)})
			case "reassigned":
				fn.Body.Append(ir.NewAssignStmt(pos, n, m))
			case "changed string":
				fn.Body.Append(ir.NewAssignStmt(pos, s, other))
			}
			got := entryProduct(fn, cond)
			valid := got != nil && *got == *productRange(2, 0)
			if valid != (mutation == "valid") {
				t.Fatalf("unexpected contract: %+v", got)
			}
		})
	}
}
