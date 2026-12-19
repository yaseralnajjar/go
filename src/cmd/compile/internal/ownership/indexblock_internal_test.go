// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"fmt"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// The point returned by the block index must be reachable by walking
// straight back from the query without crossing a write. Compare with
// a one-statement walk, including loops and unreachable fragments.
func FuzzIndexPositions(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.indexblocks", "indexblocks")
	var names []*ir.Name
	for i := range 4 {
		names = append(names, ir.NewNameAt(pos, pkg.Lookup(fmt.Sprint("i", i)), types.Types[types.TINT]))
	}
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7})
	f.Add([]byte{0, 11, 23, 27, 32, 47})
	f.Add([]byte{9, 17, 25, 33, 41, 49})
	f.Fuzz(func(t *testing.T, shape []byte) {
		if len(shape) == 0 || len(shape) > 64 {
			return
		}
		points := make([]flowPoint, len(shape))
		g := newForwardGraph()
		for k, code := range shape {
			p := &points[k]
			x := names[code%4]
			switch code / 4 % 4 {
			case 0:
				g.forward.stmt[p] = ir.NewAssignStmt(pos, x, indexInt(0))
			case 1:
				y := names[(code+1)%4]
				g.forward.stmt[p] = ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{x, y}, ir.Nodes{y, x})
			case 2:
				g.forward.stmt[p] = ir.NewAssignOpStmt(pos, ir.OADD, x, indexInt(1))
			}
			if k+1 < len(shape) && code&16 == 0 {
				g.edge(p, &points[k+1])
			}
			if code&32 != 0 {
				g.edge(p, &points[int(code>>2)%len(shape)])
			}
		}
		entry := &points[0]
		at := g.forward.indexPositions(entry)
		for k := range points {
			p := &points[k]
			for j, x := range names {
				start := at.before(p, x)
				q := p
				for steps := 0; steps < len(points) && q != start; steps++ {
					if q == entry || len(q.pred) != 1 || writesIndex(g.forward.stmt[q.pred[0]], x, nil) {
						break
					}
					q = q.pred[0]
				}
				if q != start {
					t.Fatalf("graph %v: skipped a write or path into point %d for name %d", shape, k, j)
				}
			}
		}
	})
}
