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

// Enumerate all nine possible pairs of function values at a loop head.
// An iteration can take either arm. The loop can exit at any visit,
// including the first. A nil value never authorizes a direct call.
func TestFunctionFlowModel(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.functionflow", "functionflow")
	sig := types.NewSignature(nil, nil, nil)
	a := ir.NewFunc(pos, pos, pkg.Lookup("a"), sig).Nname
	b := ir.NewFunc(pos, pos, pkg.Lookup("b"), sig).Nname
	targets := []ir.Node{nil, a, b}
	check := func(first, second, left, right, post uint8) {
		type pair struct{ x, y uint8 }
		step := func(v pair, op uint8) pair {
			switch op % 10 {
			case 0, 1, 2:
				v.x = op % 10
			case 3, 4, 5:
				v.y = op%10 - 3
			case 6:
				v.x, v.y = v.y, v.x
			case 7:
				v.x = v.y
			case 8:
				v.y = v.x
			}
			return v
		}
		initial := pair{first % 3, second % 3}
		seen := map[pair]bool{initial: true}
		queue := []pair{initial}
		want := step(initial, post).x
		for i := 0; i < len(queue); i++ {
			v := queue[i]
			if step(v, post).x != want {
				want = 0
			}
			for _, op := range []uint8{left, right} {
				w := step(v, op)
				if !seen[w] {
					queue = append(queue, w)
					seen[w] = true
				}
			}
		}

		fn := ir.NewFunc(pos, pos, pkg.Lookup("run"), sig)
		local := func(name string, typ *types.Type) *ir.Name {
			x := ir.NewNameAt(pos, pkg.Lookup(name), typ)
			x.Class, x.Curfn = ir.PAUTO, fn
			fn.Dcl = append(fn.Dcl, x)
			return x
		}
		x, y := local("x", sig), local("y", sig)
		flag := local("flag", types.Types[types.TBOOL])
		assign := func(dst, src ir.Node) ir.Node { return ir.NewAssignStmt(pos, dst, src) }
		operation := func(op uint8) ir.Node {
			switch op % 10 {
			case 0, 1, 2:
				return assign(x, targets[op%10])
			case 3, 4, 5:
				return assign(y, targets[op%10-3])
			case 6:
				return ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{x, y}, ir.Nodes{y, x})
			case 7:
				return assign(x, y)
			case 8:
				return assign(y, x)
			default:
				return assign(y, y)
			}
		}
		branch := ir.NewIfStmt(pos, flag, ir.Nodes{operation(left)}, ir.Nodes{operation(right)})
		loop := ir.NewForStmt(pos, nil, flag, nil, ir.Nodes{branch}, false)
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, x, nil)
		fn.Body = ir.Nodes{assign(x, targets[initial.x]), assign(y, targets[initial.y]), loop, operation(post), call}
		resolveLocalFunctions(fn)
		expected := targets[want]
		if expected == nil {
			expected = x
		}
		if call.Fun != expected {
			t.Fatalf("start %v, arms %d/%d, exit %d, got %v, want %v for reachable pairs %v", initial, left, right, post, call.Fun, expected, queue)
		}
	}
	for x := range uint8(3) {
		for y := range uint8(3) {
			for a := range uint8(10) {
				for b := range a + 1 {
					for post := range uint8(10) {
						check(x, y, a, b, post)
					}
				}
			}
		}
	}
}

// An unknown callback must keep its connected copies and tuple stores.
// A disjoint direct binding can still be resolved in the same graph.
func TestFunctionFlowComponents(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.components", "components")
	sig := types.NewSignature(nil, nil, nil)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("run"), sig)
	target := ir.NewFunc(pos, pos, pkg.Lookup("apply"), sig).Nname
	local := func(name string) *ir.Name {
		x := ir.NewNameAt(pos, pkg.Lookup(name), sig)
		x.Class, x.Curfn = ir.PAUTO, fn
		fn.Dcl = append(fn.Dcl, x)
		return x
	}
	x, y, z, independent := local("x"), local("y"), local("z"), local("independent")
	unknown := ir.NewNameAt(pos, pkg.Lookup("callback"), sig)
	unknown.Class = ir.PEXTERN
	store := ir.NewAssignStmt(pos, x, unknown)
	copy := ir.NewAssignStmt(pos, y, x)
	pair := ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{y, z}, ir.Nodes{x, target})
	first := ir.NewCallExpr(pos, ir.OCALLFUNC, z, nil)
	second := ir.NewCallExpr(pos, ir.OCALLFUNC, independent, nil)
	fn.Body = ir.Nodes{store, copy, pair, ir.NewAssignStmt(pos, independent, target), first, second}
	resolveLocalFunctions(fn)
	if first.Fun != z || second.Fun != target || len(fn.Body) != 5 || fn.Body[0] != store || fn.Body[1] != copy || fn.Body[2] != pair {
		t.Fatal("function binding crossed a retained parallel assignment")
	}
	if len(fn.Dcl) != 3 || fn.Dcl[0] != x || fn.Dcl[1] != y || fn.Dcl[2] != z {
		t.Fatal("lost a retained declaration or left a resolved binding")
	}
}
