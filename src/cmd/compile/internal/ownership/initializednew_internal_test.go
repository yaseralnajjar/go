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

// Only consume the exact declaration and definition emitted by the
// reader. A different binding or an extra effect must stay visible.
func TestNewInitializer(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("initialized.test", "initialized")
	fn := ir.NewFunc(pos, pos, pkg.Lookup("F"), types.NewSignature(nil, nil, nil))
	typ := types.Types[types.TINT]
	for _, change := range []string{"none", "user", "parameter", "foreign", "type", "decl", "reordered", "source", "target", "definition", "reassign", "extra", "assign init", "missing", "nil"} {
		t.Run(change, func(t *testing.T) {
			tmp := ir.NewNameAt(pos, pkg.Lookup("tmp"), typ)
			tmp.Curfn, tmp.Class = fn, ir.PAUTO
			tmp.SetAutoTemp(true)
			tmp.SetTypecheck(1)
			other := ir.NewNameAt(pos, pkg.Lookup("other"), typ)
			addr := ir.NewAddrExpr(pos, tmp)
			addr.SetType(types.NewPtr(typ))
			decl := ir.NewDecl(pos, ir.ODCL, tmp)
			as := ir.NewAssignStmt(pos, tmp, other)
			as.Def, tmp.Defn = true, as
			addr.SetInit(ir.Nodes{decl, as})
			effect := ir.NewAssignStmt(pos, other, tmp)
			switch change {
			case "user":
				tmp.SetAutoTemp(false)
			case "parameter":
				tmp.Class = ir.PPARAM
			case "foreign":
				tmp.Curfn = nil
			case "type":
				addr.SetType(types.NewPtr(types.Types[types.TUINT]))
			case "reordered":
				addr.SetInit(ir.Nodes{as, decl})
			case "decl":
				decl.X = other
			case "source":
				other.SetType(types.Types[types.TUINT])
			case "target":
				as.X = other
			case "definition":
				tmp.Defn = effect
			case "reassign":
				as.Def = false
			case "extra":
				addr.PtrInit().Append(effect)
			case "assign init":
				as.SetInit(ir.Nodes{effect})
			case "missing":
				addr.SetInit(ir.Nodes{as})
			case "nil":
				as.Y = nil
			}
			want := as
			if change != "none" {
				want = nil
			}
			if got := newInitializer(fn, addr); got != want {
				t.Fatalf("recognized initializer = %t, want %t", got != nil, want != nil)
			}
		})
	}
}
