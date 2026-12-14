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

// Give the verifier lowered control flow directly, without invoking
// source lifetime inference. Each path after invalidation must either
// leave the scope or bind a fresh view before the next use.
func TestFrameViewAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("frame.views", "views")
	fn := ir.NewFunc(pos, pos, pkg.Lookup("host"), types.NewSignature(nil, nil, nil))
	slice := types.NewSlice(types.Types[types.TUINT8])
	local := func(name string) *ir.Name {
		v := ir.NewNameAt(pos, pkg.Lookup(name), slice)
		v.Class, v.Curfn = ir.PAUTO, fn
		return v
	}
	s, v := local("s"), local("v")
	bind := ir.NewAssignStmt(pos, v, s)
	bind.Def = true
	v.Defn = bind
	read := ir.NewUnaryExpr(pos, ir.OCLEAR, v)
	grow := ir.NewAssignStmt(pos, s, ir.NewCallExpr(pos, ir.OAPPEND, nil, ir.Nodes{s, ir.NewInt(pos, 1)}))
	cond := ir.NewBool(pos, true)
	early := ir.NewReturnStmt(pos, nil)
	loop := func(body ...ir.Node) ir.Node { return ir.NewForStmt(pos, nil, cond, nil, body, false) }
	arm := func(body ...ir.Node) ir.Node { return ir.NewIfStmt(pos, cond, body, nil) }
	free := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipFree"), types.NewSignature(nil, []*types.Field{
		types.NewField(pos, nil, types.NewPtr(slice.Elem())), types.NewField(pos, nil, types.Types[types.TUINTPTR]),
	}, nil))
	addr := ir.NewUnaryExpr(pos, ir.OSPTR, s)
	addr.SetType(types.NewPtr(slice.Elem()))
	drop := ir.NewCallExpr(pos, ir.OCALLFUNC, free.Nname, ir.Nodes{addr, ir.NewUintptr(pos, 256)})
	for _, tc := range []struct {
		name  string
		body  ir.Nodes
		valid bool
	}{
		{"before growth", ir.Nodes{bind, read, grow}, true},
		{"after growth", ir.Nodes{bind, grow, read}, false},
		{"one path grows", ir.Nodes{bind, arm(grow), read}, false},
		{"growing path returns", ir.Nodes{bind, arm(grow, early), read}, true},
		{"growth backedge", ir.Nodes{bind, loop(read, grow)}, false},
		{"rebind each iteration", ir.Nodes{loop(bind, read, grow)}, true},
		{"bypass declaration", ir.Nodes{arm(bind), read}, false},
		{"before release", ir.Nodes{bind, read, drop}, true},
		{"after release", ir.Nodes{bind, drop, read}, false},
		{"before binding", ir.Nodes{read, bind}, false},
		{"implicit range use", ir.Nodes{bind, ir.NewRangeStmt(pos, nil, ir.NewNameAt(pos, pkg.Lookup("element"), slice.Elem()), v, ir.Nodes{grow}, false)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn.Body = tc.body
			a := fixedAudit{
				owners:     map[*ir.Name]frameOwner{s: {def: ir.NewAssignStmt(pos, s, nil), bytes: 256}},
				statements: map[ir.Node]ir.Node{bind: fn},
			}
			a.findViews(fn)
			a.verifyViews(fn)
			if len(a.views) != 1 || (a.problem == "") != tc.valid {
				t.Fatalf("unexpected verdict: %q", a.problem)
			}
		})
	}
}
