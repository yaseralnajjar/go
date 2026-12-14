// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
	"testing"
)

func TestWorkerAdapterAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("worker.audit", "audit")
	word := types.Types[types.TINT]
	void := types.NewSignature(nil, nil, nil)
	channel := types.NewChan(word, types.Cboth)
	params := []*types.Field{types.NewField(pos, nil, channel), types.NewField(pos, nil, word)}
	target := ir.NewFunc(pos, pos, pkg.Lookup("worker"), types.NewSignature(nil, params, nil))
	record := types.NewField(pos, pkg.Lookup("values"), types.NewArray(word, 4))
	captures := ir.NewNameAt(pos, pkg.Lookup("args"), types.NewStruct([]*types.Field{record}))
	captures.Class = ir.PEXTERN
	runtimeCall := func(name string, args ...ir.Node) *ir.CallExpr {
		f := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup(name), void)
		return ir.NewCallExpr(pos, ir.OCALLFUNC, f.Nname, args)
	}
	for _, change := range []string{"valid", "signed", "limit", "inclusive", "base", "subscript", "size", "no guard", "wrong id", "channel", "field", "missing return", "extra call", "missing trap"} {
		t.Run(change, func(t *testing.T) {
			adapter := ir.NewFunc(pos, pos, pkg.Lookup("adapter"), void)
			local := func(name string) *ir.Name {
				x := ir.NewNameAt(pos, pkg.Lookup(name), word)
				x.Class, x.Curfn = ir.PAUTO, adapter
				x.SetAutoTemp(true)
				return x
			}
			id := local("id")
			plan := workerPlan{captures: captures, sites: []workerSite{{slots: []int{257}, index: local("i"), count: 4, base: 1, target: target.Nname}}}
			offset := func(k int64) *ir.BinaryExpr {
				r := ir.NewBinaryExpr(pos, ir.OSUB, id, ir.NewInt(pos, k))
				r.SetType(word)
				return r
			}
			unsigned := ir.NewConvExpr(pos, ir.OCONVNOP, types.Types[types.TUINT], offset(1))
			test := ir.NewBinaryExpr(pos, ir.OLT, unsigned, ir.NewInt(pos, 4))
			handle := runtimeCall("ownershipSharedChan", ir.NewUintptr(pos, 257), ir.NewUintptr(pos, 0), ir.NewUintptr(pos, 0))
			ch := ir.NewConvExpr(pos, ir.OCONVNOP, channel, handle)
			field := ir.NewSelectorExpr(pos, ir.ODOT, captures, record.Sym)
			field.SetType(record.Type)
			field.Selection = record
			value := ir.NewIndexExpr(pos, field, offset(1))
			value.SetBounded(true)
			value.SetType(word)
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, target.Nname, ir.Nodes{ch, value})
			arm := ir.NewIfStmt(pos, test, ir.Nodes{call, ir.NewReturnStmt(pos, nil)}, nil)
			load := ir.NewAssignStmt(pos, id, runtimeCall("ownershipWorkerID"))
			adapter.Body = ir.Nodes{load, arm, runtimeCall("ownershipFatal")}
			switch change {
			case "signed":
				unsigned.SetType(word)
			case "limit":
				test.Y = ir.NewInt(pos, 5)
			case "inclusive":
				test.SetOp(ir.OLE)
			case "base":
				unsigned.X = offset(2)
			case "subscript":
				value.Index = offset(0)
			case "size":
				field.SetType(types.NewArray(word, 3))
			case "no guard":
				arm.Cond = ir.NewBool(pos, true)
			case "wrong id":
				load.X = local("other")
			case "channel":
				handle.Args[0] = ir.NewUintptr(pos, 1)
			case "field":
				field.Selection = record.Copy()
			case "missing return":
				arm.Body = arm.Body[:1]
			case "extra call":
				arm.Body = append(arm.Body, call)
			case "missing trap":
				adapter.Body = adapter.Body[:2]
			}
			if plan.validAdapter(adapter, id) != (change == "valid") {
				t.Fatal("incorrect dispatch proof")
			}
		})
	}
}
