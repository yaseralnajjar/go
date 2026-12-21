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

// Construct the lowered graph without using the cleanup emitter. In
// particular a locally correct guard may still be on the wrong edge.
func TestReservationAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("test.reservation", "reservation")
	ptr := types.NewPtr(types.Types[types.TINT64])
	name := func(s string) *ir.Name {
		x := ir.NewNameAt(pos, pkg.Lookup(s), ptr)
		x.Class = ir.PAUTO
		return x
	}
	x, y, result := name("x"), name("y"), name("result")
	result.Class = ir.PPARAMOUT
	declare := func(p *ir.Name) *ir.AssignStmt {
		as := ir.NewAssignStmt(pos, p, nil)
		as.SetInit(ir.Nodes{ir.NewDecl(pos, ir.ODCL, p)})
		return as
	}
	a, b := declare(x), declare(y)
	slots := reservations{x: a, y: b}
	free := func(p *ir.Name) ir.Node {
		return auditRuntimeCall("ownershipFree", p, ir.NewUintptr(pos, 8))
	}
	guard := func(p *ir.Name, body ir.Node) ir.Node {
		test := ir.NewBinaryExpr(pos, ir.ONE, p, ir.NewNilExpr(pos, ptr))
		return ir.NewIfStmt(pos, test, ir.Nodes{body}, nil)
	}
	drop := func(p *ir.Name) ir.Node { return guard(p, free(p)) }
	cond := ir.NewNameAt(pos, pkg.Lookup("cond"), types.Types[types.TBOOL])
	cond.Class = ir.PAUTO
	branch := func(body ...ir.Node) ir.Node { return ir.NewIfStmt(pos, cond, body, nil) }
	loop := func(body ...ir.Node) ir.Node { return ir.NewForStmt(pos, nil, cond, nil, body, false) }
	next := ir.NewBranchStmt(pos, ir.OCONTINUE, nil)
	stop := ir.NewBranchStmt(pos, ir.OBREAK, nil)
	exit := ir.NewReturnStmt(pos, nil)
	save := ir.NewAssignStmt(pos, result, x)
	ret := ir.NewReturnStmt(pos, ir.Nodes{result})
	read := ir.NewAssignStmt(pos, name("tmp"), x)
	for _, tc := range []struct {
		name  string
		body  ir.Nodes
		valid bool
	}{
		{"nested", ir.Nodes{a, b, drop(y), drop(x)}, true},
		{"return outer", ir.Nodes{a, b, save, drop(y), ret}, true},
		{"return inner", ir.Nodes{b, a, save, drop(y), ret}, true},
		{"early return", ir.Nodes{a, branch(drop(x), exit), drop(x)}, true},
		{"skip declaration", ir.Nodes{branch(a, drop(x))}, true},
		{"iteration", ir.Nodes{loop(a, branch(drop(x), next), drop(x))}, true},
		{"never released", ir.Nodes{a}, false},
		{"wrong order", ir.Nodes{a, b, drop(x), drop(y)}, false},
		{"wrong operand", ir.Nodes{a, b, guard(x, free(y)), drop(y)}, false},
		{"duplicate release", ir.Nodes{a, drop(x), drop(x)}, false},
		{"after release", ir.Nodes{a, drop(x), read}, false},
		{"unguarded", ir.Nodes{a, free(x)}, false},
		{"unbalanced exit", ir.Nodes{a, branch(exit), drop(x)}, false},
		{"skipped declaration", ir.Nodes{branch(a), drop(x)}, false},
		{"continue leak", ir.Nodes{loop(a, branch(next), drop(x))}, false},
		{"break leak", ir.Nodes{loop(a, branch(stop), drop(x))}, false},
		{"header drop", ir.Nodes{a, loop(drop(x)), drop(x)}, false},
		{"released result", ir.Nodes{a, save, drop(x), ret}, false},
		{"changed source", ir.Nodes{a, save, ir.NewAssignStmt(pos, x, nil), ret}, false},
		{"changed result", ir.Nodes{a, save, ir.NewAssignStmt(pos, result, nil), ret}, false},
		{"wrong return", ir.Nodes{a, save, branch(exit), ret}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if problem := slots.verify(tc.body); (problem == "") != tc.valid {
				t.Fatalf("verification %q, want valid=%t", problem, tc.valid)
			}
		})
	}
}
