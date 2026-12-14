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

func TestArrayViewIdentity(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("array.view", "view")
	fn := ir.NewFunc(pos, pos, pkg.Lookup("borrow"), types.NewSignature(nil, nil, nil))
	elem := types.Types[types.TUINT8]
	for _, change := range []string{"base", "lower", "upper", "capacity", "heap", "address", "definition"} {
		t.Run(change, func(t *testing.T) {
			root := ir.NewNameAt(pos, pkg.Lookup("a"), types.NewArray(elem, 8))
			root.Class, root.Curfn = ir.PAUTO, fn
			p := ir.NewNameAt(pos, pkg.Lookup("p"), types.NewSlice(elem))
			p.Class, p.Curfn = ir.PAUTO, fn
			addr := ir.NewAddrExpr(pos, root)
			v := ir.NewSliceExpr(pos, ir.OSLICE3ARR, addr, ir.NewInt(pos, 1), ir.NewInt(pos, 3), ir.NewInt(pos, 4))
			def := ir.NewAssignStmt(pos, p, v)
			def.Def, p.Defn = true, def
			c := checker{reborrows: map[*ir.Name]loan{p: {root: root}}}
			c.recordStackViews()
			b := c.localBorrows[p]
			if !validArrayView(fn, p, b) {
				t.Fatal("rejected original view")
			}
			switch change {
			case "base":
				addr.X = ir.NewNameAt(pos, pkg.Lookup("b"), root.Type())
			case "lower":
				v.Low = ir.NewInt(pos, 0)
			case "upper":
				v.High = ir.NewInt(pos, 4)
			case "capacity":
				v.Max = ir.NewInt(pos, 5)
			case "heap":
				root.SetEsc(ir.EscHeap)
			case "address":
				p.SetAddrtaken(true)
			case "definition":
				p.Defn = ir.Copy(def)
			}
			if validArrayView(fn, p, b) {
				t.Fatal("accepted changed view")
			}
		})
	}
}
