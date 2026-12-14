// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Compare planned evaluation points with a trace of calls in the source
// prefix. Stop at the first control or failure boundary. Each nested
// call has its own storage and may not outlive the scalar it produces.
func FuzzOperandOrder(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("operand.order", "order")
	word := types.Types[types.TINT]
	ptr := types.NewPtr(word)
	function := func(name string, result *types.Type) *ir.Func {
		sig := types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, result)})
		return ir.NewFunc(pos, pos, pkg.Lookup(name), sig)
	}
	factory := function("makeCell", ptr)
	consumer := function("read", word)
	predicate := function("test", types.Types[types.TBOOL])
	prev := typecheck.Target
	defer func() { typecheck.Target = prev }()
	typecheck.Target = &ir.Package{OwnershipSummaries: map[*ir.Func]ir.OwnershipSummary{factory: {Result: freshResult}}}
	call := func(fn *ir.Func, args ...ir.Node) *ir.CallExpr {
		v := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, args)
		v.SetType(fn.Type().Result(0).Type)
		return v
	}
	f.Add([]byte{0, 1, 2, 3, 4, 2, 1})
	f.Add([]byte{1, 2, 0, 2, 5, 1})
	f.Add([]byte{2, 2, 1, 6, 1})
	f.Fuzz(func(t *testing.T, data []byte) {
		var want []ir.Node
		keep := 0
		stopped := false
		args := make(ir.Nodes, min(len(data), 32))
		for i, b := range data[:len(args)] {
			var action ir.Node
			switch b % 8 {
			case 0:
				args[i] = ir.NewInt(pos, 0)
				continue
			case 1:
				action = call(factory)
			case 2:
				action = call(consumer)
			case 3:
				action = call(consumer, call(factory))
			case 4:
				expr := ir.NewBinaryExpr(pos, ir.ODIV, call(consumer), call(consumer, call(factory)))
				expr.SetType(word)
				args[i] = expr
				stopped = true
				continue
			case 5, 6:
				op := []ir.Op{ir.OANDAND, ir.OOROR}[b%8-5]
				expr := ir.NewLogicalExpr(pos, op, call(predicate), call(predicate, call(factory)))
				expr.SetType(types.Types[types.TBOOL])
				args[i] = expr
				stopped = true
				continue
			case 7:
				x := call(consumer)
				x.SetInit(ir.Nodes{call(consumer)})
				args[i] = x
				stopped = true
				continue
			}
			args[i] = action
			if !stopped {
				want = append(want, action)
				if b%8 != 2 {
					keep = len(want)
				}
			}
		}
		before := slices.Clone(args)
		plan := temporaryInputs(call(consumer, args...))
		if !slices.Equal(before, args) || len(plan) != keep {
			t.Fatalf("changed inputs or scheduled %d calls, want %d", len(plan), keep)
		}
		for i, step := range plan {
			v := want[i].(*ir.CallExpr)
			if *step.slot != v || (step.owner == v) != (v.Fun == factory.Nname) || len(step.inputs) != len(v.Args) ||
				len(step.inputs) > 0 && (step.inputs[0].owner != v.Args[0] || step.inputs[0].slot != &v.Args[0]) {
				t.Fatalf("unexpected step %d for %v", i, data)
			}
		}
	})
}
