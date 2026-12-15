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
