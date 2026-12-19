// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// The oracle executes a lock protocol on two variables. Compare it with
// the compiler's structural check, keeping the association of each
// record with its lock fixed even when an entire lock pair disappears.
func FuzzMutexGuards(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	old := types.LocalPkg
	defer func() { types.LocalPkg = old }()
	pkg := types.NewPkg("ownership.guards", "guards")
	types.LocalPkg = pkg
	syncPkg := types.NewPkg("sync", "sync")
	mutex := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, syncPkg.Lookup("RWMutex")))
	word := types.Types[types.TINT]
	mutex.SetUnderlying(types.NewStruct([]*types.Field{types.NewField(pos, syncPkg.Lookup("state"), word)}))
	ptr := types.NewPtr(mutex)
	global := func(name string, typ *types.Type) *ir.Name {
		v := ir.NewNameAt(pos, pkg.Lookup(name), typ)
		v.Class = ir.PEXTERN
		v.SetTypecheck(1)
		return v
	}
	locks := [2]*ir.Name{global("mu", mutex), global("other", mutex)}
	data := [2]*ir.Name{global("x", word), global("y", word)}
	guards := map[*ir.Name]*ir.Name{data[0]: locks[0], data[1]: locks[1]}
	local := ir.NewNameAt(pos, pkg.Lookup("local"), word)
	local.Class = ir.PAUTO
	lit := ir.NewBasicLit(pos, word, constant.MakeInt64(1))
	cond := ir.NewBasicLit(pos, types.Types[types.TBOOL], constant.MakeBool(true))
	sig := types.NewSignature(nil, nil, nil)
	call := func(lock *ir.Name, op string) *ir.CallExpr {
		method := types.NewField(pos, pkg.Lookup(op), types.NewSignature(types.NewField(pos, nil, ptr), nil, nil))
		method.Nname = ir.NewFunc(pos, pos, syncPkg.Lookup("(*RWMutex)."+op), method.Type).Nname
		sel := ir.NewSelectorExpr(pos, ir.OMETHEXPR, ir.TypeNode(ptr), method.Sym)
		sel.Selection = method
		addr := ir.NewAddrExpr(pos, lock)
		addr.SetType(ptr)
		return ir.NewCallExpr(pos, ir.OCALLFUNC, sel, ir.Nodes{addr})
	}
	// The low bits choose acquire, release, or an access. Bit 3
	// selects the second variable. Bit 4 corrupts the generated IR.
	for _, seed := range [][]byte{
		{}, {0, 4, 5, 2}, {1, 4, 3}, {8, 13, 10}, {0, 12, 2}, {1, 5, 3}, {4}, {5}, {0, 4}, {4, 2}, {0, 4, 3}, {0, 4, 10},
		{0, 6, 2}, {1, 7, 3}, {0, 6, 15, 2}, {0, 5, 2, 1, 4, 3}, {0, 4, 2, 4}, {0, 4, 0, 2, 2},
		{16, 5, 2}, {0, 5, 18}, {0, 20, 2}, {1, 22, 3},
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, ops []byte) {
		if len(ops) > 48 {
			return
		}
		fn := ir.NewFunc(pos, pos, pkg.Lookup("work"), sig)
		want := true
		held := -1
		read := false
		for _, op := range ops {
			i := int(op >> 3 & 1)
			v := data[i]
			var n ir.Node
			switch op & 7 {
			case 0, 1:
				want = want && held < 0
				held, read = i, op&1 != 0
				name := "Lock"
				if read {
					name = "RLock"
				}
				n = call(locks[i], name)
			case 2, 3:
				reader := op&1 != 0
				want = want && held == i && read == reader
				held = -1
				name := "Unlock"
				if reader {
					name = "RUnlock"
				}
				n = call(locks[i], name)
			default:
				write := op&1 != 0
				want = want && held == i && (!write || !read)
				if write {
					n = ir.NewAssignStmt(pos, v, lit)
				} else {
					n = ir.NewAssignStmt(pos, local, v)
				}
				if op&2 != 0 {
					n = ir.NewIfStmt(pos, cond, nil, ir.Nodes{n})
				}
			}
			if op&16 != 0 {
				want = false
				if c, ok := n.(*ir.CallExpr); ok {
					// Keep the apparent operation but replace the selected method.
					sel := c.Fun.(*ir.SelectorExpr)
					sel.Selection.Nname = call(locks[i], "Other").Fun.(*ir.SelectorExpr).Selection.Nname
				} else {
					// An extra statement before the access can change lock state.
					n.(ir.InitNode).SetInit(ir.Nodes{call(locks[i], "Unlock")})
				}
			}
			fn.Body = append(fn.Body, n)
		}
		want = want && held < 0
		if got := verifyMutexes(fn, guards); got != want {
			t.Fatalf("operations %v: valid = %v, want %v", ops, got, want)
		}
		if len(guards) != 2 || guards[data[0]] != locks[0] || guards[data[1]] != locks[1] {
			t.Fatal("changed inferred guards")
		}
	})
}
