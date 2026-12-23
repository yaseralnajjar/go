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
		roots.projectShared(worker)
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
