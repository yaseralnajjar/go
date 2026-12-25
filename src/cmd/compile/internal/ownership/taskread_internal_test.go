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

// Evaluate a sequence of field reads independently, using field numbers
// rather than IR identity. Repeated reads should use one parameter.
// Inserting a store, an initializer or an address invalidates the capture.
func FuzzTaskProjection(f *testing.F) {
	initReleaseTestTypes()
	old := types.LocalPkg
	defer func() { types.LocalPkg = old }()
	pkg := types.NewPkg("task.projection", "proj")
	types.LocalPkg = pkg
	pos := src.NoXPos
	word := types.Types[types.TINT]
	var fields []*types.Field
	for i := range 8 {
		fields = append(fields, types.NewField(pos, pkg.LookupNum("F", i), word))
	}
	ptr := types.NewPtr(types.NewStruct(fields))
	types.CalcSize(ptr.Elem())
	sig := types.NewSignature(nil, nil, nil)
	task := ir.NewFunc(pos, pos, pkg.Lookup("task"), sig)
	root := ir.NewNameAt(pos, pkg.Lookup("p"), ptr)
	root.Class = ir.PAUTO
	v := ir.NewClosureVar(pos, task, root)
	dst := ir.NewNameAt(pos, pkg.Lookup("x"), word)
	for _, input := range []string{"", "\x03", "\x02\x02\x03\x02", "\x23", "\x00\x41", "\x01\x67", "\x82", "\xc3"} {
		f.Add([]byte(input))
	}
	f.Fuzz(func(t *testing.T, input []byte) {
		if len(input) > 32 {
			return
		}
		task.Body = nil
		var reads []*ir.SelectorExpr
		valid := len(input) > 0
		var counts [8]int
		for _, code := range input {
			i := code & 7
			field := fields[i]
			x := ir.NewSelectorExpr(pos, ir.ODOTPTR, v, field.Sym)
			x.Selection = field
			x.SetType(word)
			x.SetTypecheck(1)
			reads = append(reads, x)
			counts[i]++
			var n ir.Node = ir.NewAssignStmt(pos, dst, x)
			switch code >> 5 {
			case 1:
				n = ir.NewAssignStmt(pos, x, dst)
			case 2:
				x.SetInit(ir.Nodes{ir.NewAssignStmt(pos, dst, dst)})
			case 3:
				n = ir.NewAssignStmt(pos, ir.BlankNode, ir.NewAddrExpr(pos, x))
			case 4:
				n = ir.NewAssignStmt(pos, x, x)
			case 5:
				x.Selection = nil
			case 6:
				n = ir.NewAssignOpStmt(pos, ir.OADD, x, x)
			default:
				task.Body.Append(n)
				continue
			}
			valid = false
			task.Body.Append(n)
		}
		var checks taskChecks
		var values workerParams
		params := make(map[ir.Node]*ir.Name)
		ok := checks.captureReads(task, v, 0, &values, params)
		if ok != valid {
			t.Fatalf("accepted %x = %v, want %v", input, ok, valid)
		}
		if !ok {
			return
		}
		distinct := 0
		for _, n := range counts {
			if n > 0 {
				distinct++
			}
		}
		if len(values.args) != distinct || len(values.decls) != distinct || len(values.fields) != distinct || len(checks.loads) != distinct || len(params) != len(input) {
			t.Fatalf("expected %d distinct projections and %d uses", distinct, len(input))
		}
		for j, x := range reads {
			if x.X != v {
				t.Fatal("edited source before committing projection")
			}
			var found bool
			for k, p := range values.decls {
				if p != params[x] {
					continue
				}
				arg, ok := values.args[k].(*ir.SelectorExpr)
				if !ok || arg.X != root || arg.Selection != fields[input[j]&7] || checks.loads[arg] != task || values.fields[k].Nname != p || p.Type() != word || p.Curfn != task || p.Class != ir.PPARAM {
					t.Fatal("projection mismatch")
				}
				found = true
			}
			if !found {
				t.Fatal("missing parameter")
			}
		}
	})
}

// Repeated array elements share a field declaration. Each distinct
// combination of element and field must have its own scalar parameter.
// An invalid intermediate node must prevent lifting the entire task.
func FuzzTaskArray(f *testing.F) {
	initReleaseTestTypes()
	old := types.LocalPkg
	defer func() { types.LocalPkg = old }()
	pkg := types.NewPkg("task.array", "array")
	types.LocalPkg = pkg
	pos := src.NoXPos
	word := types.Types[types.TINT64]
	row := types.NewStruct([]*types.Field{
		types.NewField(pos, pkg.Lookup("Tag"), types.Types[types.TUINT8]),
		types.NewField(pos, pkg.Lookup("X"), word),
		types.NewField(pos, pkg.Lookup("Y"), word),
	})
	array := types.NewArray(row, 4)
	types.CalcSize(array)
	task := ir.NewFunc(pos, pos, pkg.Lookup("task"), types.NewSignature(nil, nil, nil))
	root := ir.NewNameAt(pos, pkg.Lookup("p"), types.NewPtr(array))
	root.Class = ir.PAUTO
	v := ir.NewClosureVar(pos, task, root)
	dst := ir.NewNameAt(pos, pkg.Lookup("dst"), word)
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 0, 1})
	f.Add([]byte{3, 11})
	f.Add([]byte{4, 19})
	f.Fuzz(func(t *testing.T, seq []byte) {
		if len(seq) > 24 {
			return
		}
		task.Body = nil
		valid := len(seq) > 0
		var reads []*ir.SelectorExpr
		for _, code := range seq {
			field := row.Field(1 + int(code&1))
			base := ir.NewStarExpr(pos, v)
			base.SetType(array)
			base.SetTypecheck(1)
			idx := ir.NewIndexExpr(pos, base, ir.NewInt(pos, int64(code>>1&3)))
			idx.SetType(row)
			idx.SetTypecheck(1)
			x := ir.NewSelectorExpr(pos, ir.ODOT, idx, field.Sym)
			x.Selection = field
			x.SetType(word)
			x.SetTypecheck(1)
			reads = append(reads, x)
			stmt := ir.NewAssignStmt(pos, dst, x)
			switch code >> 3 & 7 {
			case 0:
				task.Body.Append(stmt)
				continue
			case 1:
				idx.Index = ir.NewInt(pos, 4)
			case 2:
				idx.Index = dst
			case 3:
				idx.RType = dst
			case 4:
				base.SetInit(ir.Nodes{ir.NewAssignStmt(pos, dst, dst)})
			case 5:
				x.Prealloc = dst
			case 6:
				idx.SetInit(ir.Nodes{ir.NewAssignStmt(pos, dst, dst)})
			case 7:
				stmt = ir.NewAssignStmt(pos, x, dst)
			}
			valid = false
			task.Body.Append(stmt)
		}
		var c taskChecks
		var values workerParams
		params := make(map[ir.Node]*ir.Name)
		if c.captureReads(task, v, 0, &values, params) != valid {
			t.Fatalf("wrong admission for %x", seq)
		}
		if !valid {
			return
		}
		seen := make(map[byte]*ir.Name)
		for i, x := range reads {
			key := seq[i] & 7
			if seen[key] == nil {
				k := len(seen)
				if k >= len(values.args) {
					t.Fatal("collapsed distinct elements")
				}
				arg := values.args[k].(*ir.SelectorExpr)
				idx := arg.X.(*ir.IndexExpr)
				if arg.Selection != x.Selection || idx == x.X || bound(idx.Index, -1) != int64(key>>1) || idx.X.(*ir.StarExpr).X != root || c.loads[arg] != task {
					t.Fatal("wrong array element or field")
				}
				seen[key] = values.decls[k]
			}
			if params[x] != seen[key] || x.X.(*ir.IndexExpr).X.(*ir.StarExpr).X != v {
				t.Fatal("changed source or misrouted use")
			}
		}
		if len(seen) != len(values.args) {
			t.Fatal("duplicated load")
		}
	})
}

// At every possible launch point compare the compiler's index with
// an independent suffix scan. A closure store can run on either side
// of any cut, even if its declaration precedes the launch.
func FuzzScalarPublication(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("task.publication", "publication")
	sig := types.NewSignature(nil, nil, nil)
	word := types.Types[types.TINT]
	for _, input := range [][]byte{{0}, {0, 1, 2, 3}, {0, 4, 8, 12, 16, 20}, {4, 6, 18, 1}, {8, 24}, {0, 28}, {0, 16, 9, 11, 22, 13, 7}} {
		f.Add(input)
	}
	f.Fuzz(func(t *testing.T, input []byte) {
		if len(input) > 64 {
			return
		}
		fn := ir.NewFunc(pos, pos, pkg.Lookup("main"), sig)
		var names [4]*ir.Name
		for i := range names {
			v := ir.NewNameAt(pos, pkg.LookupNum("v", i), word)
			v.Curfn, v.Class = fn, ir.PAUTO
			names[i] = v
		}
		for _, code := range input {
			x := names[code&3]
			value := ir.NewInt(pos, 1)
			var stmt ir.Node = ir.NewAssignStmt(pos, x, value)
			switch code >> 2 & 7 {
			case 1:
				stmt = ir.NewAssignOpStmt(pos, ir.OADD, x, value)
			case 2:
				stmt = ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{x}, ir.Nodes{value})
			case 3:
				stmt = ir.NewRangeStmt(pos, x, nil, value, nil, false)
			case 4:
				stmt = ir.NewIfStmt(pos, ir.NewBool(pos, true), ir.Nodes{stmt}, nil)
			case 5:
				child := ir.NewFunc(pos, pos, pkg.Lookup("child"), sig)
				child.Body = ir.Nodes{ir.NewAssignStmt(pos, ir.NewClosureVar(pos, child, x), value)}
				stmt = &ir.ClosureExpr{Func: child}
			case 6:
				stmt = ir.NewBranchStmt(pos, ir.OGOTO, pkg.Lookup("loop"))
			case 7:
				stmt = ir.NewBlockStmt(pos, nil)
			}
			fn.Body.Append(stmt)
		}
		last := lastScalarWrites(fn)
		for i, x := range names {
			end, ok := last[x]
			for cut := range input {
				seen, stable := false, true
				for j, code := range input {
					op := code >> 2 & 7
					if op == 6 {
						stable = false
					}
					if int(code&3) != i || op >= 6 {
						continue
					}
					seen = true
					if op == 5 || j >= cut {
						stable = false
					}
				}
				if (ok && end <= cut) != (seen && stable) {
					t.Fatalf("input %x, v%d at %d: got end %d, seen=%t stable=%t", input, i, cut, end, seen, stable)
				}
			}
		}
	})
}
