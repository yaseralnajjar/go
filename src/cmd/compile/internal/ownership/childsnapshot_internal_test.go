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

// Equal-typed leaves still have independent locations in both the
// caller's record and the child's snapshot.
func TestChildRecordAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("worker.record", "record")
	word := types.Types[types.TUINT64]
	pair := types.NewArray(word, 2)
	types.CalcSize(pair)
	root := ir.NewNameAt(pos, pkg.Lookup("pair"), pair)
	root.Class = ir.PPARAM
	other := ir.NewNameAt(pos, pkg.Lookup("other"), pair)
	other.Class = ir.PPARAM
	field := func(x *ir.Name, i int64) ir.Node {
		n := ir.NewIndexExpr(pos, x, ir.NewInt(pos, i))
		n.Index.SetType(types.Types[types.TINT])
		n.SetType(word)
		return n
	}
	read := func(i, n int64) ir.Node {
		f := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipChildArg"), types.NewSignature(nil, nil, nil))
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, f.Nname, ir.Nodes{ir.NewInt(pos, i), ir.NewInt(pos, n)})
		for _, arg := range call.Args {
			arg.SetType(types.Types[types.TINT])
		}
		call.SetType(word)
		return call
	}
	for _, change := range []string{"valid", "swap", "duplicate", "wrong source", "out of bounds", "missing", "wrong arity", "extra read"} {
		t.Run(change, func(t *testing.T) {
			input := ir.Nodes{field(root, 0), field(root, 1)}
			output := ir.Nodes{read(0, 2), read(1, 2)}
			switch change {
			case "swap":
				input[0], input[1] = input[1], input[0]
				output[0], output[1] = output[1], output[0]
			case "duplicate":
				input[1] = input[0]
				output[1] = output[0]
			case "wrong source":
				input[1] = field(other, 1)
			case "out of bounds":
				input[1] = field(root, 2)
			case "missing":
				output = output[:1]
			case "wrong arity":
				output[1] = read(1, 3)
			case "extra read":
				output = append(output, read(2, 3))
			}
			wantSource := change == "valid" || change == "wrong arity" || change == "extra read" || change == "missing"
			if validChildFields(input, root, pair, 0) != wantSource {
				t.Fatal("incorrect snapshot source proof")
			}
			value := ir.NewCompLitExpr(pos, ir.OARRAYLIT, pair, output)
			r := childReader{count: 2}
			wantValue := change == "valid" || change == "wrong source" || change == "out of bounds"
			if (r.valid(value, pair) && r.index == r.count) != wantValue {
				t.Fatal("incorrect snapshot reconstruction")
			}
		})
	}
}
