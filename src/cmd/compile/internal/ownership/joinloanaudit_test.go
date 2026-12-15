// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Cross-check forward provenance against backward demand on graphs with
// joins, cycles, simultaneous accesses and fresh bindings. A fallthrough
// edge keeps every generated point reachable from entry.
func FuzzJoinedLoans(f *testing.F) {
	initReleaseTestTypes()
	ptr := types.NewPtr(types.Types[types.TINT])
	slice := types.NewSlice(types.Types[types.TINT])
	f.Add([]byte{255, 1, 255, 4, 255, 2})
	f.Add([]byte{255, 1, 255, 2, 255, 4})
	f.Add([]byte{0, 1, 255, 4})
	f.Add([]byte{0, 1, 0, 12, 0, 17})
	f.Add([]byte{4, 1, 4, 2, 0, 64, 3, 4, 2, 2})
	f.Add([]byte{0, 0, 2, 1, 3, 2, 1, 8, 5, 4})
	f.Fuzz(func(t *testing.T, b []byte) {
		n := min(len(b)/2, 64)
		if n == 0 {
			return
		}
		x, a, z := new(ir.Name), new(ir.Name), new(ir.Name)
		places := [...]loan{{root: a, hi: 1}, {root: a, lo: 1, hi: 2}, {root: z, hi: 1}}
		plan := joinedLoan{decl: new(ir.AssignStmt), sources: make(map[*ir.AssignStmt]loan)}
		forward := forwardFlow{stmt: make(map[*flowPoint]ir.Node), next: make(map[*flowPoint][]*flowPoint)}
		g := flowGraph{forward: &forward, uses: map[*ir.Name][]*flowPoint{x: nil, a: nil, z: nil}}
		points := make([]flowPoint, n+1)
		forward.stmt[&points[0]] = plan.decl
		g.edge(&points[0], &points[1])
		for i := range n {
			p := &points[i+1]
			if i+1 < n {
				g.edge(p, &points[i+2])
			}
			if k := int(b[2*i]); k < n {
				g.edge(p, &points[k+1])
			}
			flags := b[2*i+1]
			if flags&3 != 0 {
				as := new(ir.AssignStmt)
				forward.stmt[p] = as
				plan.sources[as] = places[flags&3-1]
				continue
			}
			for j, name := range []*ir.Name{x, a, z} {
				bits := flags >> (2*j + 2) & 3
				if bits != 0 {
					access := loan{root: name, hi: 1}
					if name == a {
						switch b[2*i] >> 6 {
						case 1:
							access.lo, access.hi = 1, 2
						case 2:
							access.hi = -1
						case 3:
							access.hi = 2
						}
					}
					g.access(p, flowAccess{loan: access, read: bits == 1})
				}
			}
		}
		entry := &points[0]
		x.SetType(ptr)
		inferred := plan.safe(&forward, entry, x)
		audited := true
		for _, place := range places {
			if !plan.verify(&g, entry, x, place) {
				audited = false
				break
			}
		}
		if inferred != audited {
			t.Fatalf("inferred=%t audited=%t graph=%x", inferred, audited, b[:2*n])
		}
		x.SetType(slice)
		inferred = plan.safe(&forward, entry, x)
		audited = audited && plan.stableAfterUse(&forward, x)
		if inferred != audited {
			t.Fatalf("slice inferred=%t audited=%t graph=%x", inferred, audited, b[:2*n])
		}
	})
}
