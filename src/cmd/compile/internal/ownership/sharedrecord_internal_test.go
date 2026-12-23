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

// At each level two arrays name any two arrays from the preceding
// level. Compare the captured leaf with a walk over the original edge
// numbers. Repeated edges must neither duplicate a leaf nor change its
// identity when the path crosses a second worker boundary.
func FuzzSharedRecordPaths(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.graph", "graph")
	sig := types.NewSignature(nil, nil, nil)
	ptr := types.NewPtr(types.Types[types.TINT])
	for i := range 16 {
		f.Add([]byte{byte(i), 6, 9}, uint16(i), i%2 == 0)
	}
	f.Fuzz(func(t *testing.T, edges []byte, path uint16, child bool) {
		if len(edges) > 14 {
			return
		}
		old := types.LocalPkg
		types.LocalPkg = pkg
		defer func() { types.LocalPkg = old }()
		main := ir.NewFunc(pos, pos, pkg.Lookup("entry"), sig)
		main.Dcl = make([]*ir.Name, 0, 8)
		roots := make(localRecords)
		var names [2]*ir.Name
		for i := range names {
			names[i] = main.NewLocal(pos, pkg.LookupNum("p", i), ptr)
		}
		inputs := names
		ir.WithFunc(main, func() {
			for level, mask := range edges {
				previous := names
				typ := types.NewArray(previous[0].Type(), 2)
				types.CalcSize(typ)
				for i := range names {
					x := main.NewLocal(pos, pkg.LookupNum("a", level*2+i), typ)
					lit := ir.NewCompLitExpr(pos, ir.OARRAYLIT, typ, ir.Nodes{previous[mask>>(2*i)&1], previous[mask>>(2*i+1)&1]})
					lit.SetTypecheck(1)
					roots[x] = roots.sharedRecord(main, lit, &main.Body)
					names[i] = x
				}
			}
		})
		if len(edges) == 0 {
			return
		}
		if len(main.Body) != 4 {
			t.Fatalf("materialized %d leaves, want 4", len(main.Body))
		}
		parent := ir.NewFunc(pos, pos, pkg.Lookup("parent"), sig)
		parent.ClosureParent = main
		worker := parent
		if child {
			worker = ir.NewFunc(pos, pos, pkg.Lookup("child"), sig)
			worker.ClosureParent = parent
		}
		id := path & 1
		root := captureLocal(worker, names[id])
		roots[root] = roots[names[id]]
		var expr ir.Node = root
		for level := len(edges) - 1; level >= 0; level-- {
			path >>= 1
			index := path & 1
			id = (uint16(edges[level]) >> (2*id + index)) & 1
			at := ir.NewIndexExpr(pos, expr, ir.NewInt(pos, int64(index)))
			at.SetType(expr.Type().Elem())
			at.SetTypecheck(1)
			expr = at
		}
		ret := ir.NewReturnStmt(pos, ir.Nodes{expr})
		worker.Body = ir.Nodes{ret}
		roots.projectShared(worker, nil)
		x, ok := ret.Results[0].(*ir.Name)
		if !ok || x.Curfn != worker || !x.IsClosureVar() || x.Outer.Curfn != worker.ClosureParent {
			t.Fatalf("lost worker capture for %x", edges)
		}
		def := x.Canonical().Defn.(*ir.AssignStmt)
		if def.Y != inputs[id] {
			t.Fatalf("edges %x: captured %v, want %v", edges, def.Y, inputs[id])
		}
	})
}

// Walk the numbered graph independently of the compiler. A borrow
// freezes exactly the edges traversed, even when a path loops back
// through the same node or reaches a node through two incoming links.
func FuzzSharedRecordLoans(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.edges", "edges")
	node := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, pkg.Lookup("Node")))
	ptr := types.NewPtr(node)
	fields := []*types.Field{
		types.NewField(pos, pkg.Lookup("Left"), ptr),
		types.NewField(pos, pkg.Lookup("Right"), ptr),
		types.NewField(pos, pkg.Lookup("Value"), types.NewPtr(types.Types[types.TINT])),
	}
	node.SetUnderlying(types.NewStruct(fields))
	types.CalcSize(node)
	for i := range 8 {
		f.Add(uint64(0x123456789abcdef0), uint32(0xf0f0), uint8(i), uint8(23))
	}
	f.Fuzz(func(t *testing.T, links uint64, bits uint32, root, depth uint8) {
		var nodes [8]*localRecord
		for i := range nodes {
			nodes[i] = newRecord(nil, nil)
		}
		next := func(i, j int) int { return int(links>>(6*i+3*j)) & 7 }
		for i, r := range nodes {
			for j := range 2 {
				r.children[recordKey{field: fields[j]}] = nodes[next(i, j)]
			}
		}
		x := ir.NewNameAt(pos, pkg.Lookup("x"), ptr)
		i := int(root & 7)
		g := recordGraph{roots: localRecords{x: nodes[i]}, loans: make(map[recordPlace]map[*ir.GoDeferStmt]bool)}
		var want [8][3]bool
		var expr ir.Node = x
		for step := 0; step <= int(depth%33); step++ {
			edge := 2
			if step != int(depth%33) {
				edge = int(bits>>step) & 1
			}
			want[i][edge] = true
			field := fields[edge]
			sel := ir.NewSelectorExpr(pos, ir.ODOTPTR, expr, field.Sym)
			sel.Selection = field
			sel.SetType(field.Type)
			sel.SetTypecheck(1)
			expr = sel
			if edge != 2 {
				i = next(i, edge)
			}
		}
		site := ir.NewGoDeferStmt(pos, ir.OGO, nil)
		g.borrow(expr, site)
		if !g.loans[recordPlace{root: x}][site] {
			t.Fatal("root left unprotected")
		}
		for i, r := range nodes {
			for j, field := range fields {
				p := recordPlace{parent: r, key: recordKey{field: field}}
				if got := g.loans[p][site]; got != want[i][j] {
					t.Fatalf("node %d edge %d: loan=%t, want %t", i, j, got, want[i][j])
				}
			}
		}
	})
}

func TestSharedRecordWaitAudit(t *testing.T) {
	pos := src.NoXPos
	site := ir.NewGoDeferStmt(pos, ir.OGO, nil)
	wait := new(ir.RangeStmt)
	main := &ir.Func{Body: ir.Nodes{site, wait, new(ir.RangeStmt)}}
	tasks := taskChecks{recordWaits: map[*ir.GoDeferStmt]ir.Node{site: wait}}
	if !tasks.verifyRecordWaits(main, channelJoins{site: {at: 1}}) {
		t.Fatal("lost original join")
	}
	for _, joins := range []channelJoins{nil, {site: {at: 0}}, {site: {at: 2}}, {site: {at: 3}}, {site: {at: 1, waiter: site}}} {
		if tasks.verifyRecordWaits(main, joins) {
			t.Fatal("accepted a missing, replaced or delegated wait")
		}
	}
}
