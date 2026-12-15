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

func TestSnapshotAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	str := types.Types[types.TSTRING]
	pkg := types.NewPkg("snapshot.test", "snapshot")
	fn := ir.NewFunc(pos, pos, pkg.Lookup("check"), types.NewSignature(nil, nil, nil))
	defs := make(snapshotDefs)
	name := func(s string) *ir.Name {
		x := ir.NewNameAt(pos, pkg.Lookup(s), str)
		x.Curfn, x.Class = fn, ir.PAUTO
		return x
	}
	declare := func(s string, v ir.Node) *ir.Name {
		x := name(s)
		as := ir.NewAssignStmt(pos, x, v)
		as.Def = true
		x.Defn = as
		defs[x] = as
		return x
	}
	create := func(s string) *ir.Name {
		v := ir.NewAddStringExpr(pos, ir.Nodes{ir.NewString(pos, s), ir.NewString(pos, s)})
		v.SetType(str)
		return declare(s, v)
	}
	free := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipFreeString"),
		types.NewSignature(nil, []*types.Field{types.NewField(pos, nil, str)}, nil))
	drop := func(v ir.Node) ir.Node { return ir.NewCallExpr(pos, ir.OCALLFUNC, free.Nname, ir.Nodes{v}) }
	loop := func(body ...ir.Node) ir.Node { return ir.NewForStmt(pos, nil, ir.NewBool(pos, true), nil, body, false) }
	branch := func(a, b ir.Nodes) ir.Node { return ir.NewIfStmt(pos, ir.NewBool(pos, true), a, b) }
	a, b, c := create("a"), create("b"), create("c")
	alias := declare("copy", b)
	view := ir.NewSliceExpr(pos, ir.OSLICESTR, b, ir.NewInt(pos, 1), nil, nil)
	view.SetType(str)
	sub := declare("sub", view)
	list := ir.NewNameAt(pos, pkg.Lookup("parts"), types.NewSlice(str))
	list.Curfn, list.Class = fn, ir.PAUTO
	fn.Dcl = append(fn.Dcl, list)
	pack := ir.NewAssignStmt(pos, list, ir.NewCompLitExpr(pos, ir.OSLICELIT, list.Type(), ir.Nodes{a, sub}))
	pack.Def = true
	list.Defn = pack
	readList := ir.NewCallExpr(pos, ir.OPRINT, nil, ir.Nodes{list})
	header := func(s string, source ir.Node) *ir.Name {
		v := ir.NewNameAt(pos, pkg.Lookup(s), list.Type())
		v.Curfn, v.Class = fn, ir.PAUTO
		as := ir.NewAssignStmt(pos, v, source)
		as.Def = true
		v.Defn = as
		return v
	}
	head := header("head", ir.NewSliceExpr(pos, ir.OSLICE, list, nil, ir.NewInt(pos, 1), nil))
	copyHead := header("copyHead", head)
	tail := header("tail", ir.NewSliceExpr(pos, ir.OSLICE, copyHead, ir.NewInt(pos, 1), ir.NewInt(pos, 2), nil))
	// The declaration table need not be in execution order.
	fn.Dcl = append([]*ir.Name{tail, copyHead, head}, fn.Dcl...)
	readTail := ir.NewCallExpr(pos, ir.OPRINT, nil, ir.Nodes{tail})
	tmp := name("tmp")
	tmp.SetAutoTemp(true)
	save := ir.NewAssignStmt(pos, tmp, alias)
	ret := ir.NewReturnStmt(pos, ir.Nodes{tmp})
	end := ir.NewReturnStmt(pos, nil)
	// Reconstruct just the outgoing transfer from the frame epilogue.
	// Only storage with a known acquisition can leave this frame.
	t.Run("frame result", func(t *testing.T) {
		audit := fixedAudit{viewCaller: fn, containers: map[*ir.AssignStmt]*ir.Name{defs[b].(*ir.AssignStmt): b}}
		for _, tc := range []struct {
			name string
			body ir.Nodes
			want *ir.Name
		}{
			{"whole alias", ir.Nodes{save, drop(a)}, b},
			{"missing store", nil, nil},
			{"view", ir.Nodes{ir.NewAssignStmt(pos, tmp, sub)}, nil},
			{"foreign storage", ir.Nodes{ir.NewAssignStmt(pos, tmp, c)}, nil},
			{"overwritten", ir.Nodes{save, ir.NewAssignStmt(pos, tmp, ir.NewString(pos, ""))}, nil},
		} {
			if got := audit.returnedSnapshot(ret, tc.body); got != tc.want {
				t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
			}
		}
	})

	guarded := func(nested bool, cleanup ...ir.Node) ir.Node {
		cond := ir.NewBinaryExpr(pos, ir.OEQ, ir.NewInt(pos, 0), ir.NewInt(pos, 0))
		cond.SetType(types.Types[types.TBOOL])
		stmt := ir.NewAssignStmt(pos, ir.BlankNode, cond)
		init := ir.Nodes{branch(append(cleanup, end), nil)}
		if nested {
			cond.SetInit(init)
			stmt.Y = ir.NewLogicalExpr(pos, ir.OANDAND, ir.NewBool(pos, true), cond)
		} else {
			stmt.SetInit(init)
		}
		return stmt
	}
	for _, tc := range []struct {
		name           string
		body           ir.Nodes
		returns, valid bool
	}{
		{"list view", ir.Nodes{defs[a], defs[b], defs[sub], pack, head.Defn, copyHead.Defn, tail.Defn, readTail, drop(b), drop(a)}, false, true},
		{"expired list view", ir.Nodes{defs[a], defs[b], defs[sub], pack, head.Defn, copyHead.Defn, tail.Defn, drop(b), readTail, drop(a)}, false, false},
		{"list read", ir.Nodes{defs[a], defs[b], defs[sub], pack, readList, drop(b), drop(a)}, false, true},
		{"expired list element", ir.Nodes{defs[a], defs[b], defs[sub], pack, drop(b), readList, drop(a)}, false, false},
		{"guard", ir.Nodes{defs[a], guarded(false, drop(a)), drop(a)}, false, true},
		{"lost in guard", ir.Nodes{defs[a], guarded(false), drop(a)}, false, false},
		{"nested guard", ir.Nodes{defs[a], guarded(true, drop(a)), drop(a)}, false, true},
		{"lost in nested guard", ir.Nodes{defs[a], guarded(true), drop(a)}, false, false},
		{"repeated in guard", ir.Nodes{defs[a], guarded(false, drop(a), drop(a)), drop(a)}, false, false},
		{"branch", ir.Nodes{defs[a], branch(ir.Nodes{drop(a), end}, nil), drop(a)}, false, true},
		{"backedge", ir.Nodes{loop(defs[a], drop(a))}, false, true},
		{"transfer middle", ir.Nodes{defs[a], defs[b], defs[c], defs[alias], save, drop(c), drop(a), ret}, true, true},
		{"wrong order", ir.Nodes{defs[a], defs[b], drop(a), drop(b)}, false, false},
		{"forgotten", ir.Nodes{defs[a], end}, false, false},
		{"duplicate", ir.Nodes{defs[a], drop(a), drop(a)}, false, false},
		{"after drop", ir.Nodes{defs[b], drop(b), defs[alias]}, false, false},
		{"drop view", ir.Nodes{defs[b], defs[sub], drop(sub)}, false, false},
		{"drop expression", ir.Nodes{defs[b], drop(view)}, false, false},
		{"lost on branch", ir.Nodes{defs[a], branch(ir.Nodes{drop(a)}, nil)}, false, false},
		{"lost on backedge", ir.Nodes{loop(defs[a])}, false, false},
		{"moved and dropped", ir.Nodes{defs[b], defs[alias], save, drop(b), ret}, true, false},
		{"moved view", ir.Nodes{defs[b], defs[sub], ir.NewAssignStmt(pos, tmp, sub), ret}, true, false},
		{"overwritten", ir.Nodes{defs[b], defs[alias], save, ir.NewAssignStmt(pos, tmp, ir.NewString(pos, "")), ret}, true, false},
		{"wrong result", ir.Nodes{defs[b], defs[alias], save, ir.NewReturnStmt(pos, ir.Nodes{alias})}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn.Body = tc.body
			if problem := verifySnapshots(fn, defs, tc.returns); (problem == "") != tc.valid {
				t.Errorf("valid=%v, got %q", tc.valid, problem)
			}
		})
	}
}
