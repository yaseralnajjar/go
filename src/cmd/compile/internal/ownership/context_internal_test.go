// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Build the final scheduler handles without going through contextPlan.
// Only forward edges between unbuffered signals in the same table are
// valid. Vary both endpoints independently, including hidden operands.
func FuzzSignalLink(f *testing.F) {
	initReleaseTestTypes()
	old := base.Ctxt.Pkgpath
	base.Ctxt.Pkgpath = "main"
	defer func() { base.Ctxt.Pkgpath = old }()
	pos := src.NoXPos
	pkg := types.NewPkg("signal.audit", "main")
	sig := types.NewSignature(nil, nil, nil)
	makeChan := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipSharedChan"), sig)
	link := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipSignalLink"), sig)
	for _, pair := range [][2]byte{{0, 1}, {2, 3}, {1, 0}, {2, 2}, {1, 4}} {
		f.Add(pair[0], pair[1], byte(4), byte(4), byte(0))
	}
	for i := range 8 {
		f.Add(byte(0), byte(1), byte(2), byte(2), byte(1<<i))
	}
	f.Fuzz(func(t *testing.T, from, to, n, m, edit byte) {
		main := ir.NewFunc(pos, pos, pkg.Lookup("main"), sig)
		declare := func(name string, index, count, bits byte) ir.Node {
			elem := types.NewStruct(nil)
			if bits&1 != 0 {
				elem = types.Types[types.TINT]
			}
			typ := types.NewChan(elem, types.Cboth)
			ch := ir.NewNameAt(pos, pkg.Lookup(name), typ)
			ch.Curfn, ch.Class = main, ir.PAUTO
			args := ir.Nodes{ir.NewUintptr(pos, int64(index)), ir.NewUintptr(pos, int64(count)), ir.NewUintptr(pos, int64(bits&2)), ir.NewUintptr(pos, 0)}
			makeCall := ir.NewCallExpr(pos, ir.OCALLFUNC, makeChan.Nname, args)
			decl := ir.NewAssignStmt(pos, ch, ir.NewConvExpr(pos, ir.OCONVNOP, typ, makeCall))
			decl.Def, ch.Defn = true, decl
			main.Body.Append(decl)
			handle := ir.NewConvExpr(pos, ir.OCONVNOP, types.Types[types.TUNSAFEPTR], ch)
			if bits&4 != 0 {
				handle.SetInit(ir.Nodes{ir.NewBlockStmt(pos, nil)})
			}
			if bits&8 != 0 {
				ch.SetAddrtaken(true)
			}
			return handle
		}
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, link.Nname, ir.Nodes{declare("p", from, n, edit), declare("q", to, m, edit>>4)})
		main.Body.Append(call)
		p, q := signalLink(main, call)
		want := edit == 0 && n == m && from < to && to < n
		if (p != nil) != want || (q != nil) != want {
			t.Fatalf("edge %d/%d -> %d/%d, edit %#x: want valid=%v", from, n, to, m, edit, want)
		}
	})
}
