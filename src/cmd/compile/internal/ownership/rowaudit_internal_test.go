// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Rebuild the snapshot independently of bindString. Retaining the
// header past the copy would leave a borrow into a released row.
func TestRowSnapshotAudit(t *testing.T) {
	initReleaseTestTypes()
	old := typecheck.Target
	typecheck.Target = ir.NewPackage(true)
	defer func() { typecheck.Target = old }()
	pos := src.NoXPos
	pkg := types.NewPkg("row.snapshot", "snapshot")
	fn := ir.NewFunc(pos, pos, pkg.Lookup("copyRow"), types.NewSignature(nil, nil, nil))
	for _, elem := range []*types.Type{types.Types[types.TUINT8], types.Types[types.TINT32]} {
		op := ir.OBYTES2STR
		if elem.Kind() == types.TINT32 {
			op = ir.ORUNES2STR
		}
		for _, change := range []string{"valid", "missing declaration", "different declaration", "extra use", "late store", "conversion effect", "address", "outer frame", "wrong source", "storage"} {
			t.Run(elem.String()+"/"+change, func(t *testing.T) {
				row := types.NewSlice(elem)
				rows := ir.NewNameAt(pos, pkg.Lookup("rows"), types.NewSlice(row))
				tmp := ir.NewNameAt(pos, pkg.Lookup("tmp"), row)
				dst := ir.NewNameAt(pos, pkg.Lookup("text"), types.Types[types.TSTRING])
				for _, x := range []*ir.Name{rows, tmp, dst} {
					x.Curfn, x.Class = fn, ir.PAUTO
				}
				tmp.SetAutoTemp(true)
				idx := ir.NewIndexExpr(pos, rows, ir.NewInt(pos, 0))
				idx.SetType(row)
				def := ir.NewAssignStmt(pos, tmp, idx)
				def.SetInit(ir.Nodes{ir.NewDecl(pos, ir.ODCL, tmp)})
				conv := ir.NewConvExpr(pos, op, dst.Type(), tmp)
				out := ir.NewAssignStmt(pos, dst, conv)
				out.SetInit(ir.Nodes{def})
				fn.Body = ir.Nodes{out}
				info := ir.OwnershipStringSnapshot{Source: tmp}
				switch change {
				case "missing declaration":
					def.SetInit(nil)
				case "different declaration":
					def.SetInit(ir.Nodes{ir.NewDecl(pos, ir.ODCL, dst)})
				case "extra use":
					fn.Body.Append(ir.NewReturnStmt(pos, ir.Nodes{tmp}))
				case "late store":
					out.PtrInit().Append(ir.NewBlockStmt(pos, nil))
				case "conversion effect":
					conv.PtrInit().Append(ir.NewBlockStmt(pos, nil))
				case "address":
					tmp.SetAddrtaken(true)
				case "outer frame":
					tmp.Curfn = nil
				case "wrong source":
					info.Source = rows
				case "storage":
					info.Storage = rows
				}
				typecheck.Target.OwnershipStringSnapshots = map[*ir.ConvExpr]ir.OwnershipStringSnapshot{conv: info}
				if got := validRowUses(fn, map[*ir.Name]*ir.Name{rows: nil}); got != (change == "valid") {
					t.Fatalf("validRowUses = %v", got)
				}
			})
		}
	}
}
