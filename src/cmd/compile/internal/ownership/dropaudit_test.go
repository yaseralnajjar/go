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

// Build a graph independently of last-use selection. A single drop
// following a join may serve both paths, but a drop on only one path
// must not make a later read through an alias safe.
func TestPointerLifetimeAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("test.pointerlife", "pointerlife")
	ptr := types.NewPtr(types.Types[types.TINT64])
	name := func(sym string) *ir.Name {
		x := ir.NewNameAt(pos, pkg.Lookup(sym), ptr)
		x.Class = ir.PAUTO
		return x
	}
	x, y, q := name("x"), name("y"), name("q")
	a, b := ir.NewAssignStmt(pos, x, name("input")), ir.NewAssignStmt(pos, y, name("other"))
	free := func(x *ir.Name, size int64) ir.Node {
		return auditRuntimeCall("ownershipFree", x, ir.NewUintptr(pos, size))
	}
	drop, other := free(x, 8), free(y, 8)
	cond := ir.NewNameAt(pos, pkg.Lookup("cond"), types.Types[types.TBOOL])
	branch := func(body ...ir.Node) ir.Node { return ir.NewIfStmt(pos, cond, body, nil) }
	exit := ir.NewReturnStmt(pos, nil)
	read := ir.NewAssignStmt(pos, name("use"), q)
	hidden := ir.NewAssignStmt(pos, name("save"), x)
	hidden.SetInit(ir.Nodes{free(x, 8)})
	for _, tc := range []struct {
		name  string
		body  ir.Nodes
		valid bool
	}{
		{"early", ir.Nodes{a, b, read, drop, other}, true},
		{"branch", ir.Nodes{a, branch(read, free(x, 8), exit), drop, b, other}, true},
		{"loop", ir.Nodes{ir.NewForStmt(pos, nil, cond, nil, ir.Nodes{a, read, drop}, false), b, other}, true},
		{"lost", ir.Nodes{a, b, other}, false},
		{"duplicate", ir.Nodes{a, drop, free(x, 8), b, other}, false},
		{"read after drop", ir.Nodes{a, drop, read, b, other}, false},
		{"loan drop", ir.Nodes{a, free(q, 8), drop, b, other}, false},
		{"bad size", ir.Nodes{a, branch(free(x, 4), exit), drop, b, other}, false},
		{"missing on exit", ir.Nodes{a, branch(exit), drop, b, other}, false},
		{"partial drop", ir.Nodes{a, branch(free(x, 8)), drop, b, other}, false},
		{"nested release", ir.Nodes{a, hidden, drop, b, other}, false},
	} {
		life := localLifetimes{
			defs:  map[*ir.Name]*ir.AssignStmt{x: a, y: b},
			roots: map[*ir.Name]*ir.Name{x: x, y: y, q: x},
			drops: map[ir.Node]*ir.Name{drop: x, other: y},
		}
		if problem := life.verify(tc.body); (problem == "") != tc.valid {
			t.Errorf("%s: got %q, want valid=%v", tc.name, problem, tc.valid)
		}
	}
}

// The source program may clear and refill a map. Only a generated
// retirement can end the obligation, and only at a statement boundary.
func TestMapLifetimeAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("test.maplife", "maplife")
	word := types.Types[types.TINT]
	typ := types.NewMap(word, word)
	m := ir.NewNameAt(pos, pkg.Lookup("m"), typ)
	m.Class = ir.PAUTO
	mk := ir.NewMakeExpr(pos, ir.OMAKEMAP, ir.NewInt(pos, 0), nil)
	mk.SetType(typ)
	def := ir.NewAssignStmt(pos, m, mk)
	def.Def = true
	m.Defn = def
	clear := func() ir.Node { return ir.NewUnaryExpr(pos, ir.OCLEAR, m) }
	user, drop, unwind := clear(), clear(), clear()
	read := ir.NewAssignStmt(pos, ir.BlankNode, ir.NewUnaryExpr(pos, ir.OLEN, m))
	hidden := ir.NewAssignStmt(pos, ir.BlankNode, ir.NewInt(pos, 0))
	hidden.SetInit(ir.Nodes{drop})
	cond := ir.NewNameAt(pos, pkg.Lookup("cond"), types.Types[types.TBOOL])
	branch := func(body ...ir.Node) ir.Node { return ir.NewIfStmt(pos, cond, body, nil) }
	for _, tc := range []struct {
		name  string
		body  ir.Nodes
		valid bool
	}{
		{"refill", ir.Nodes{def, user, read, drop}, true},
		{"branch", ir.Nodes{def, branch(unwind, ir.NewReturnStmt(pos, nil)), read, drop}, true},
		{"user clear only", ir.Nodes{def, user}, false},
		{"late use", ir.Nodes{def, drop, read}, false},
		{"second release", ir.Nodes{def, drop, unwind}, false},
		{"branch leak", ir.Nodes{def, branch(ir.NewReturnStmt(pos, nil)), drop}, false},
		{"nested drop", ir.Nodes{def, hidden}, false},
		{"partial", ir.Nodes{def, branch(unwind), read, drop}, false},
	} {
		life := localLifetimes{
			defs:   map[*ir.Name]*ir.AssignStmt{m: def},
			roots:  map[*ir.Name]*ir.Name{m: m},
			drops:  map[ir.Node]*ir.Name{drop: m},
			tables: map[ir.Node]*ir.Name{drop: m},
		}
		if ir.Any(ir.NewBlockStmt(pos, tc.body), func(n ir.Node) bool { return n == unwind }) {
			life.tables[unwind] = m
		}
		if problem := life.verify(tc.body); (problem == "") != tc.valid {
			t.Errorf("%s: got %q, want valid=%v", tc.name, problem, tc.valid)
		}
	}
}

// Rebuild the branch directly so the audit must catch a misplaced
// release without relying on the placement pass to describe its edits.
func TestBranchLifetimeAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("test.branchlife", "branchlife")
	ptr := types.NewPtr(types.Types[types.TINT64])
	x := ir.NewNameAt(pos, pkg.Lookup("x"), ptr)
	x.Class = ir.PAUTO
	alias := ir.NewNameAt(pos, pkg.Lookup("view"), ptr)
	def := ir.NewAssignStmt(pos, x, ir.NewNameAt(pos, pkg.Lookup("input"), ptr))
	cond := ir.NewNameAt(pos, pkg.Lookup("cond"), types.Types[types.TBOOL])
	read := ir.NewAssignStmt(pos, ir.BlankNode, alias)
	free := func() ir.Node { return auditRuntimeCall("ownershipFree", x, ir.NewUintptr(pos, 8)) }
	l, r := free(), free()
	for _, tc := range []struct {
		name        string
		left, right ir.Nodes
		valid       bool
	}{
		{"both", ir.Nodes{read, l}, ir.Nodes{r}, true},
		{"missing", ir.Nodes{read, l}, nil, false},
		{"misplaced", ir.Nodes{l, r}, ir.Nodes{read}, false},
		{"read after", ir.Nodes{l, read}, ir.Nodes{r}, false},
		{"repeat", ir.Nodes{ir.NewForStmt(pos, nil, cond, nil, ir.Nodes{l}, false)}, ir.Nodes{r}, false},
		{"duplicate", ir.Nodes{read, l}, ir.Nodes{r, free()}, false},
	} {
		branch := ir.NewIfStmt(pos, cond, tc.left, tc.right)
		life := localLifetimes{
			defs:     map[*ir.Name]*ir.AssignStmt{x: def},
			roots:    map[*ir.Name]*ir.Name{x: x, alias: x},
			drops:    map[ir.Node]*ir.Name{l: x, r: x},
			branches: map[ir.Node]*ir.IfStmt{l: branch, r: branch},
		}
		if problem := life.verify(ir.Nodes{def, branch}); (problem == "") != tc.valid {
			t.Errorf("%s: got %q, want valid=%v", tc.name, problem, tc.valid)
		}
	}
}
