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

// A two-slot model tracks the exact release order. An optional read
// cannot alter it. An optional release of a live array makes at least
// one path invalid, regardless of the following operations.
func FuzzListResultAudit(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("list.result.fuzz", "lists")
	sig := types.NewSignature(nil, nil, nil)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("check"), sig)
	list := types.NewSlice(types.Types[types.TSTRING])
	alloc := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipMakeSlice"), sig)
	free := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipFreeList"), sig)
	defs := make(map[*ir.Name]*ir.AssignStmt)
	var ops [2][8]ir.Node
	for i, name := range []string{"a", "b"} {
		local := func(name string) *ir.Name {
			x := ir.NewNameAt(pos, pkg.Lookup(name), list)
			x.Class, x.Curfn = ir.PAUTO, fn
			fn.Dcl = append(fn.Dcl, x)
			return x
		}
		x := local(name)
		n := ir.NewInt(pos, 2)
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, alloc.Nname, ir.Nodes{n, n, ir.NewUintptr(pos, list.Elem().Size())})
		call.SetType(list)
		as := ir.NewAssignStmt(pos, x, call)
		x.Defn, as.Def = as, true
		defs[x] = as
		y := local("view" + name)
		view := ir.NewAssignStmt(pos, y, x)
		y.Defn, view.Def = view, true
		read := ir.NewCallExpr(pos, ir.OPRINT, nil, ir.Nodes{x})
		alias := ir.NewCallExpr(pos, ir.OPRINT, nil, ir.Nodes{y})
		drop := ir.NewCallExpr(pos, ir.OCALLFUNC, free.Nname, ir.Nodes{x})
		optional := func(stmt ir.Node) ir.Node { return ir.NewIfStmt(pos, ir.NewBool(pos, true), ir.Nodes{stmt}, nil) }
		replace := ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{x, ir.BlankNode}, ir.Nodes{ir.NewNilExpr(pos, list), ir.NewInt(pos, 0)})
		ops[i] = [8]ir.Node{
			ir.NewBlockStmt(pos, ir.Nodes{as, view}), read, alias, drop, optional(alias), optional(drop),
			replace, optional(ir.NewAssignStmt(pos, y, ir.NewNilExpr(pos, list))),
		}
	}
	f.Add([]byte{0, 1, 4, 9, 6})
	f.Add([]byte{0, 1, 6, 9})
	f.Add([]byte{0, 6, 4})
	f.Add([]byte{0, 10, 6})
	f.Add([]byte{0, 12, 6})
	f.Add([]byte{0, 14, 6})
	f.Fuzz(func(t *testing.T, program []byte) {
		fn.Body = nil
		var live, seen [2]bool
		var stack []int
		ok := true
		for _, op := range program[:min(32, len(program))] {
			i, k := int(op&1), int(op>>1)%len(ops[0])
			fn.Body = append(fn.Body, ops[i][k])
			switch k {
			case 0:
				ok = ok && !seen[i]
				seen[i], live[i] = true, true
				stack = append(stack, i)
			case 1, 2, 4:
				ok = ok && live[i]
			case 3:
				if len(stack) == 0 || stack[len(stack)-1] != i {
					ok = false
					break
				}
				stack = stack[:len(stack)-1]
				live[i] = false
			case 5, 6, 7:
				ok = false
			}
		}
		ok = ok && len(stack) == 0
		if reason := verifyListResults(fn, defs); (reason == "") != ok {
			t.Fatalf("program %v: valid=%v, diagnostic %q", program, ok, reason)
		}
	})
}
