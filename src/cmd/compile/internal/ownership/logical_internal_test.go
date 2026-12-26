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

// Evaluate the source with Go's short circuit operators. Interpret
// only assignments and branches on the lowered side. Both the trace
// through the first fault and the successful result must agree.
func FuzzLogicalUnwind(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("logical.unwind", "logical")
	boolean := types.Types[types.TBOOL]
	sig := types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, boolean)})
	fn := ir.NewFunc(pos, pos, pkg.Lookup("step"), sig)
	dst := ir.NewNameAt(pos, pkg.Lookup("dst"), boolean)
	dst.Class = ir.PAUTO
	f.Add([]byte{1, 32})
	f.Add([]byte{0, 33, 4, 8, 1, 22})
	f.Add([]byte{33, 3, 9, 7, 15, 22, 26, 13})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 2 || len(data) > 64 {
			return
		}
		values := make(map[ir.Node]byte)
		var root ir.Node
		negate := func(v ir.Node) ir.Node {
			n := ir.NewUnaryExpr(pos, ir.ONOT, v)
			n.SetType(boolean)
			return n
		}
		for _, b := range data {
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
			call.SetType(boolean)
			values[call] = b
			var term ir.Node = call
			if b&2 != 0 {
				term = negate(term)
			}
			if root == nil {
				root = term
				continue
			}
			if b&4 != 0 {
				term, root = root, term
			}
			op := ir.OANDAND
			if b&8 != 0 {
				op = ir.OOROR
			}
			root = ir.NewLogicalExpr(pos, op, root, term)
			root.SetType(boolean)
			if b&16 != 0 {
				root = negate(root)
			}
		}
		as := ir.NewAssignStmt(pos, dst, root)
		slot, calls := valueCalls(as)
		if slot == nil || len(calls) != len(data) {
			t.Fatalf("%x: planned %d calls", data, len(calls))
		}
		// A surrounding call or parallel assignment must evaluate
		// the whole logical subtree once. No leaf may appear among
		// the unconditional calls, loads or checks.
		var order operandOrder
		if !order.collect(&as.Y) || !order.conditional || len(order.early) != 1 || order.early[0] != slot ||
			len(order.late) != 0 || len(order.loads) != 0 {
			t.Fatalf("%x: split a conditional operand", data)
		}
		var trace []ir.Node
		var failed, result bool
		var eval func(ir.Node) bool
		eval = func(v ir.Node) bool {
			if failed {
				return false
			}
			switch n := v.(type) {
			case *ir.CallExpr:
				trace = append(trace, v)
				failed = values[v]&32 != 0
				return values[v]&1 != 0
			case *ir.Name:
				if n != dst {
					t.Fatal("foreign result slot")
				}
				return result
			case *ir.UnaryExpr:
				return !eval(n.X)
			case *ir.LogicalExpr:
				if n.Op() == ir.OANDAND {
					return eval(n.X) && eval(n.Y)
				}
				return eval(n.X) || eval(n.Y)
			}
			panic("unexpected operand")
		}
		want := eval(root)
		wantFailed, wantTrace := failed, trace
		failed, trace = false, nil
		var body ir.Nodes
		storeLogical(&body, dst, *slot)
		var run func(ir.Nodes)
		run = func(list ir.Nodes) {
			for _, stmt := range list {
				if failed {
					return
				}
				switch n := stmt.(type) {
				case *ir.AssignStmt:
					if n.X != dst || logicalOperand(&n.Y) != nil {
						t.Fatal("unexpected logical assignment")
					}
					result = eval(n.Y)
				case *ir.IfStmt:
					if eval(n.Cond) {
						run(n.Body)
					} else {
						run(n.Else)
					}
				default:
					t.Fatal("unexpected statement")
				}
			}
		}
		run(body)
		*slot = dst
		got := eval(as.Y)
		if !failed && got != want || wantFailed != failed || !slices.Equal(trace, wantTrace) {
			t.Fatalf("%x: got %d calls, failure %v and value %v, want %d calls, failure %v and value %v", data, len(trace), failed, got, len(wantTrace), wantFailed, want)
		}
	})
}
