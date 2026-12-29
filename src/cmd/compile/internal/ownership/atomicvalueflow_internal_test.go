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

// Cross-check the proof at each read against concrete executions. As
// publication is permanent, a loop's first trip is the least initialized
// and zero trips give the least initialized state at the exit.
func TestAtomicValueFlow(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.valueflow", "valueflow")
	sig := types.NewSignature(nil, nil, nil)
	target := ir.NewFunc(pos, pos, pkg.Lookup("access"), sig)
	const ops = 10
	for code := range ops * ops * ops {
		fn := ir.NewFunc(pos, pos, pkg.Lookup("host"), sig)
		gate := ir.NewNameAt(pos, pkg.Lookup("gate"), types.Types[types.TBOOL])
		gate.Class, gate.Curfn = ir.PAUTO, fn
		gate.SetAddrtaken(true)
		fn.Dcl = append(fn.Dcl, gate)
		p := valuePlan{calls: make(map[*ir.CallExpr]valueAccess)}
		cell := &valueCell{present: make(map[ir.Node]bool)}
		other := &valueCell{present: make(map[ir.Node]bool)}
		value := ir.NewInt(pos, 1)
		call := func(c *valueCell, op string, args ...ir.Node) *ir.CallExpr {
			v := ir.NewCallExpr(pos, ir.OCALLFUNC, target.Nname, args)
			v.SetType(types.AnyType)
			p.calls[v] = valueAccess{cell: c, op: op, args: args}
			return v
		}
		load := func() *ir.CallExpr { return call(cell, "Load") }
		store := func() ir.Node { return call(cell, "Store", value) }
		var reads [4]*ir.CallExpr
		var actions [3]int
		for i, n := 0, code; i < len(actions); i, n = i+1, n/ops {
			k := n % ops
			actions[i] = k
			reads[i] = load()
			fn.Body = append(fn.Body, reads[i])
			var step ir.Node
			switch k {
			case 0:
				step = call(other, "Store", value)
			case 1:
				step = store()
			case 2:
				step = call(cell, "Swap", value)
			case 3:
				step = call(cell, "CompareAndSwap", nil, value)
			case 4:
				step = call(cell, "CompareAndSwap", value, value)
			case 5:
				step = ir.NewIfStmt(pos, gate, ir.Nodes{store()}, nil)
			case 6:
				step = ir.NewIfStmt(pos, gate, ir.Nodes{store()}, ir.Nodes{call(cell, "Swap", value)})
			case 7, 8:
				op := ir.OEQ
				if k == 8 {
					op = ir.ONE
				}
				test := ir.NewBinaryExpr(pos, op, load(), ir.NewNilExpr(pos, types.AnyType))
				test.SetType(gate.Type())
				step = ir.NewIfStmt(pos, test, ir.Nodes{store()}, nil)
			case 9:
				step = ir.NewForStmt(pos, nil, gate, nil, ir.Nodes{store()}, false)
			}
			fn.Body = append(fn.Body, step)
		}
		reads[3] = load()
		fn.Body = append(fn.Body, reads[3])
		p.provePresence(fn, nil)
		var empty [4]bool
		for choices := range 1 << len(actions) {
			var v any
			for i, k := range actions {
				empty[i] = empty[i] || v == nil
				switch k {
				case 1, 2, 6:
					v = 1
				case 3, 7:
					if v == nil {
						v = 1
					}
				case 4, 8:
					if v != nil {
						v = 1
					}
				case 5, 9:
					if choices&(1<<i) != 0 {
						v = 1
					}
				}
			}
			empty[3] = empty[3] || v == nil
		}
		for i, read := range reads {
			if cell.present[read] == empty[i] {
				t.Fatalf("actions %v, read %d: proved present %t, reachable empty %t", actions, i, cell.present[read], empty[i])
			}
		}
	}
}
