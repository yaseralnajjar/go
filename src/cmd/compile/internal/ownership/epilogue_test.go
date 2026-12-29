// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Each byte selects a set of live owners at one exit. Execute the
// generated jumps independently of the sharing algorithm and compare
// the result and the order of frees with the original straight-line IR.
func FuzzSharedCleanup(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.exits", "exits")
	old := types.LocalPkg
	types.LocalPkg = pkg
	defer func() { types.LocalPkg = old }()
	word := types.Types[types.TINT64]
	ptr := types.NewPtr(word)
	field := func(t *types.Type) *types.Field { return types.NewField(pos, nil, t) }
	sig := types.NewSignature(nil, nil, []*types.Field{field(word)})
	free := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipFree"), types.NewSignature(nil, []*types.Field{field(ptr), field(types.Types[types.TUINTPTR])}, nil))
	for _, seed := range [][]byte{{3, 3}, {7, 11}, {3, 11, 7, 7}, {3, 12, 3, 12}, {255, 127, 63, 31, 15, 7, 3}, {3, 6, 12, 24, 48}, {3, 7, 15, 15, 7, 3}} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, masks []byte) {
		if len(masks) < 2 || len(masks) > 24 {
			return
		}
		fn := ir.NewFunc(pos, pos, pkg.Lookup("work"), sig)
		fn.Dcl = []*ir.Name{}
		var owners [8]*ir.Name
		for i := range owners {
			owners[i] = fn.NewLocal(pos, pkg.Lookup(string(rune('a'+i))), ptr)
			owners[i].SetTypecheck(1)
		}
		var plan []ir.OwnershipEpilogue
		var want [][]*ir.Name
		for _, mask := range masks {
			result := fn.NewLocal(pos, pkg.Lookup("out"), word)
			result.SetAutoTemp(true)
			result.SetTypecheck(1)
			var releases []ir.OwnershipRelease
			for i, p := range owners {
				if mask&(1<<i) != 0 {
					releases = append(releases, ir.OwnershipRelease{Owner: p, Bytes: 8})
				}
			}
			if len(releases) < 2 {
				continue
			}
			var calls ir.Nodes
			var order []*ir.Name
			for _, r := range slices.Backward(releases) {
				order = append(order, r.Owner)
				calls = append(calls, ir.NewCallExpr(pos, ir.OCALLFUNC, free.Nname, ir.Nodes{r.Owner, ir.NewUintptr(pos, 8)}))
			}
			block := ir.NewBlockStmt(pos, append(calls, ir.NewReturnStmt(pos, ir.Nodes{result})))
			fn.Body = append(fn.Body, block)
			plan = append(plan, ir.OwnershipEpilogue{Block: block, Result: result, Releases: releases})
			want = append(want, order)
		}
		if len(plan) < 2 {
			return
		}
		if !validEpilogue(fn, plan) {
			t.Fatal("lost a verified exit")
		}
		ir.WithFunc(fn, func() { LowerReturns(fn, plan) })
		labels := make(map[*types.Sym]int)
		for i, n := range fn.Body {
			if l, ok := n.(*ir.LabelStmt); ok {
				labels[l.Label] = i
			}
		}
		for i, e := range plan {
			code := e.Block.List
			pc := -1
			result := ir.Node(e.Result)
			var freed []*ir.Name
		execute:
			for {
				if len(code) == 0 {
					t.Fatal("exit fell through")
				}
				n := code[0]
				code = code[1:]
				switch n := n.(type) {
				case *ir.CallExpr:
					p := n.Args[0].(*ir.Name)
					if !staticFree(n, p, 8) {
						t.Fatal("invalid release")
					}
					freed = append(freed, p)
				case *ir.AssignStmt:
					if n.Y != result {
						t.Fatal("changed result")
					}
					result = n.X
				case *ir.BranchStmt:
					next, ok := labels[n.Label]
					if n.Op() != ir.OGOTO || !ok || next <= pc {
						t.Fatal("invalid cleanup jump")
					}
					pc = next
					code = fn.Body[pc+1:]
				case *ir.ReturnStmt:
					if len(n.Results) != 1 || n.Results[0] != result || !slices.Equal(freed, want[i]) {
						t.Fatalf("incorrect cleanup or result for masks %v at return %d", masks, i)
					}
					break execute
				default:
					t.Fatalf("unexpected instruction %T", n)
				}
			}
		}
	})
}
