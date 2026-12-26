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

func TestIntervalAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("interval.audit", "audit")
	integer := types.Types[types.TINT]
	slice := types.NewSlice(types.Types[types.TUINT8])
	v := ir.OwnershipView{Dynamic: true, Window: [2]int{2, 3}}
	for _, change := range []string{"operand", "input", "address", "tuple", "store", "missing", "duplicate", "init", "signature"} {
		t.Run(change, func(t *testing.T) {
			params := []*types.Field{
				types.NewField(pos, pkg.Lookup("s"), slice),
				types.NewField(pos, pkg.Lookup("i"), integer),
				types.NewField(pos, pkg.Lookup("j"), integer),
			}
			fn := ir.NewFunc(pos, pos, pkg.Lookup("cut"), types.NewSignature(nil, params, nil))
			fn.DeclareParams(true)
			w := intervalFor(fn, v)
			window := ir.NewSliceExpr(pos, ir.OSLICE, w.input, w.low, nil, nil)
			window.SetType(slice)
			use := ir.NewReturnStmt(pos, ir.Nodes{window})
			fn.Body = ir.Nodes{use}
			proof := proveIntervals(fn, v)
			if !proof[window].Visible || !proof.verify(fn, v) {
				t.Fatal("original proof failed")
			}
			summary := v
			switch change {
			case "operand":
				window.Low = w.high
			case "input":
				window.X = ir.NewNameAt(pos, pkg.Lookup("other"), slice)
			case "address":
				w.high.SetAddrtaken(true)
			case "tuple":
				fn.Body = ir.Nodes{ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{w.low, w.high}, ir.Nodes{w.high, w.low}), use}
			case "store":
				fn.Body = ir.Nodes{ir.NewAssignStmt(pos, w.input, w.input), use}
			case "missing":
				fn.Body = nil
			case "duplicate":
				fn.Body = append(fn.Body, use)
			case "init":
				window.PtrInit().Append(ir.NewAssignStmt(pos, w.low, w.high))
			case "signature":
				summary.Window = [2]int{3, 2}
			}
			if proof.verify(fn, summary) {
				t.Fatal("accepted changed interval")
			}
		})
	}
}
