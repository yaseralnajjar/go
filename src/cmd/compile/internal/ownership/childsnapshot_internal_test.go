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

func TestChildSnapshotAudit(t *testing.T) {
	guard := childGuardFactory()
	pos := src.NoXPos
	word := types.Types[types.TUINT64]
	integer := types.Types[types.TINT]
	pkg := types.NewPkg("worker.snapshot", "snapshot")
	x := ir.NewNameAt(pos, pkg.Lookup("x"), word)
	y := ir.NewNameAt(pos, pkg.Lookup("y"), word)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("child"), types.NewSignature(nil, nil, nil))
	source := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, ir.Nodes{x, y})
	edge := childSite{stmt: ir.NewGoDeferStmt(pos, ir.OGO, source), target: fn.Nname, tag: 3, snapshot: true}
	for _, change := range []string{"valid", "short", "missing", "swapped", "duplicated", "signed", "inactive", "unused", "padding"} {
		t.Run(change, func(t *testing.T) {
			branch := guard(3, 1)
			call := branch.Cond.(*ir.CallExpr)
			call.Args[2], call.Args[3], call.Args[4] = ir.NewInt(pos, 2), x, y
			e := edge
			switch change {
			case "short":
				call.Args[2] = ir.NewInt(pos, 1)
			case "missing":
				call.Args = call.Args[:4]
			case "swapped":
				call.Args[3], call.Args[4] = y, x
			case "duplicated":
				call.Args[4] = x
			case "signed":
				call.Args[3] = ir.NewConvExpr(pos, ir.OCONVNOP, integer, x)
			case "inactive":
				e.snapshot = false
			case "unused":
				e.snapshot = false
				call.Args[2] = ir.NewInt(pos, 0)
			case "padding":
				e.snapshot = false
				call.Args[2] = ir.NewInt(pos, 0)
				call.Args[3] = ir.NewZero(pos, word)
			}
			call.Args[2].SetType(integer)
			if validChildGuards(ir.Nodes{branch}, childLaunch{sites: []childSite{e}}) != (change == "valid") {
				t.Fatal("incorrect capture decision")
			}
		})
	}
}

// A private value is needed exactly at the targets reachable from the
// destination of a changed edge. Compute the transitive closure by rows
// independently of the compiler work list. Cycles are checked elsewhere.
func FuzzChildSnapshots(f *testing.F) {
	f.Add([]byte{0, 1, 1, 1, 2, 0, 3, 2, 0, 2, 4, 0})
	f.Add([]byte{0, 1, 0, 1, 0, 1})
	f.Add([]byte{0, 1, 0, 0, 1, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		const n = 12
		if len(data) > 3*n*n {
			return
		}
		var funcs [n]ir.Func
		var names [n]ir.Name
		var reach [n]uint16
		var changed uint16
		plans := make(map[*ir.Func]childLaunch)
		for i := range funcs {
			names[i].Func = &funcs[i]
			reach[i] = 1 << i
		}
		for len(data) >= 3 {
			i, j := data[0]%n, data[1]%n
			direct := data[2]&1 != 0
			data = data[3:]
			reach[i] |= 1 << j
			if direct {
				changed |= 1 << j
			}
			fn := &funcs[i]
			p := plans[fn]
			p.sites = append(p.sites, childSite{target: &names[j], tag: int64(j) + 1, snapshot: direct})
			plans[fn] = p
		}
		for k := range n {
			for i := range n {
				if reach[i]&(1<<k) != 0 {
					reach[i] |= reach[k]
				}
			}
		}
		var want uint16
		for i := range n {
			if changed&(1<<i) != 0 {
				want |= reach[i]
			}
		}
		propagateSnapshots(plans)
		for _, p := range plans {
			for _, edge := range p.sites {
				if edge.snapshot != (want&(1<<(edge.tag-1)) != 0) {
					t.Fatalf("target %d snapshot %v, want mask %#x", edge.tag, edge.snapshot, want)
				}
			}
		}
	})
}

func TestChildTailAudit(t *testing.T) {
	guard := childGuardFactory()
	pos := src.NoXPos
	word := types.Types[types.TUINT64]
	pkg := types.NewPkg("snapshot.tail", "tail")
	fn := ir.NewFunc(pos, pos, pkg.Lookup("child"), types.NewSignature(nil, nil, nil))
	var args ir.Nodes
	for _, name := range []string{"first", "second", "third", "fourth"} {
		args.Append(ir.NewNameAt(pos, pkg.Lookup(name), word))
	}
	source := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, args)
	edge := childSite{stmt: ir.NewGoDeferStmt(pos, ir.OGO, source), target: fn.Nname, tag: 3, snapshot: true}
	for _, change := range []string{"valid", "short", "long", "order", "reuse", "init", "address", "missing", "width"} {
		t.Run(change, func(t *testing.T) {
			branch := guard(3, 1)
			call := branch.Cond.(*ir.CallExpr)
			tail := ir.NewCompLitExpr(pos, ir.OSLICELIT, types.NewSlice(word), ir.Nodes{args[2], args[3]})
			tail.Len = 2
			call.Args[2] = ir.NewInt(pos, 4)
			call.Args[2].SetType(types.Types[types.TINT])
			call.Args[3], call.Args[4], call.Args[6] = args[0], args[1], tail
			switch change {
			case "short":
				tail.Len--
			case "long":
				tail.Len++
			case "order":
				tail.List[0], tail.List[1] = tail.List[1], tail.List[0]
			case "reuse":
				tail.List[1] = args[2]
			case "init":
				tail.PtrInit().Append(ir.NewBlockStmt(pos, nil))
			case "address":
				tail.Prealloc = args[0].(*ir.Name)
			case "missing":
				call.Args[6] = ir.NewNilExpr(pos, tail.Type())
			case "width":
				tail.SetType(types.NewSlice(types.Types[types.TUINT32]))
			}
			if validChildGuards(ir.Nodes{branch}, childLaunch{sites: []childSite{edge}}) != (change == "valid") {
				t.Fatal("incorrect snapshot verdict")
			}
		})
	}
}
