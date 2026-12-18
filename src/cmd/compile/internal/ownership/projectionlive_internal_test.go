// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"strconv"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Compare backwards propagation with a forward search from every
// point, stopping at each new binding. Each point may access multiple
// elements. Use a nonzero base offset to exercise translation as well.
func FuzzProjectionLiveness(f *testing.F) {
	initReleaseTestTypes()
	pkg := types.NewPkg("projection.live", "live")
	word := types.Types[types.TINT64]
	root := ir.NewNameAt(src.NoXPos, pkg.Lookup("p"), types.NewPtr(types.NewArray(word, 6)))
	x := ir.NewNameAt(src.NoXPos, pkg.Lookup("q"), types.NewPtr(types.NewArray(word, 4)))
	base := loan{root: root, lo: 8, hi: 40}
	f.Add([]byte{1, 2, 0, 3, 3, 1, 3, 3, 4, 4, 4, 8})
	f.Add([]byte{1, 2, 1, 2, 0, 2, 0, 1, 8})
	f.Add([]byte{1, 3, 1, 2, 3, 16, 0, 3, 4})
	f.Add([]byte{1, 1, 9, 0, 0, 32})
	f.Fuzz(func(t *testing.T, data []byte) {
		n := min(len(data)/3, 32)
		if n == 0 {
			return
		}
		g := flowGraph{uses: map[*ir.Name][]*flowPoint{x: nil}}
		points := make([]flowPoint, n)
		for i := range points {
			p := &points[i]
			for _, j := range data[3*i : 3*i+2] {
				if int(j) < n {
					g.edge(p, &points[j])
				}
			}
			flags := data[3*i+2]
			if flags&16 != 0 {
				p.def = x
				continue
			}
			if flags&32 != 0 {
				g.access(p, flowAccess{loan: loan{root: x, hi: -1}})
			}
			for j := range 4 {
				if flags&(1<<j) != 0 {
					g.access(p, flowAccess{loan: loan{root: x, lo: int64(j) * 8, hi: int64(j+1) * 8}})
				}
			}
		}
		var live liveProjections
		for i := range points {
			var seen uint32
			var reachable func(int) byte
			reachable = func(k int) byte {
				if k >= n || seen&(1<<k) != 0 || data[3*k+2]&16 != 0 {
					return 0
				}
				seen |= 1 << k
				mask := data[3*k+2] & 15
				if data[3*k+2]&32 != 0 {
					return 15
				}
				return mask | reachable(int(data[3*k])) | reachable(int(data[3*k+1]))
			}
			want := reachable(i)
			for j := range 4 {
				access := loan{root: root, lo: int64(j+1) * 8, hi: int64(j+2) * 8}
				got := live.disjoint(&g, x, &points[i], base, access)
				// An absent fact never licenses an access.
				if got != (want != 0 && want&(1<<j) == 0) {
					t.Fatalf("%x: point %d element %d disjoint %v, reachable %04b", data, i, j, got, want)
				}
			}
		}
	})
}

// Exceeding the precision budget must discard partial results, even
// when the conflicting access was encountered last. Reuse the scratch
// storage for a shorter loan to check isolation between bindings.
func TestProjectionLimit(t *testing.T) {
	initReleaseTestTypes()
	pkg := types.NewPkg("projection.limit", "limit")
	ptr := types.NewPtr(types.NewArray(types.Types[types.TUINT8], 128))
	p := ir.NewNameAt(src.NoXPos, pkg.Lookup("p"), ptr)
	base := loan{root: p, hi: 128}
	access := loan{root: p, lo: 64, hi: 65}
	var live liveProjections
	for _, n := range []int{64, 65, 1} {
		q := ir.NewNameAt(src.NoXPos, pkg.Lookup("q"), ptr)
		g := flowGraph{uses: map[*ir.Name][]*flowPoint{q: nil}}
		at := new(flowPoint)
		for i := range n {
			g.access(at, flowAccess{loan: loan{root: q, lo: int64(i), hi: int64(i + 1)}})
		}
		if live.disjoint(&g, q, at, base, access) != (n <= 64) {
			t.Fatalf("incorrect decision for %d parts", n)
		}
		for _, b := range []loan{base.unknown(), {root: p, hi: 128, ranged: true}, {root: p, hi: 128, viaRelay: true}} {
			if live.disjoint(&g, q, at, b, access) {
				t.Fatal("narrowed uncertain base")
			}
		}
		if live.disjoint(&g, q, at, base, base) {
			t.Fatal("allowed replacement")
		}
	}
}

// Repeatedly solve a loop with up to 64 distinct accesses. A change
// near the end must propagate around the backedge to the first use.
func BenchmarkProjectionLiveness(b *testing.B) {
	initReleaseTestTypes()
	pkg := types.NewPkg("bench.projection", "projection")
	ptr := types.NewPtr(types.NewArray(types.Types[types.TUINT8], 128))
	q := ir.NewNameAt(src.NoXPos, pkg.Lookup("q"), ptr)
	for _, n := range []int{8, 64, 256, 1024} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			g := flowGraph{uses: map[*ir.Name][]*flowPoint{q: nil}}
			points := make([]flowPoint, n)
			for i := range points {
				j := int64(i % 64)
				g.access(&points[i], flowAccess{loan: loan{root: q, lo: j, hi: j + 1}})
				g.edge(&points[i], &points[(i+1)%n])
			}
			var live liveProjections
			want := uint64(1)<<min(n, 64) - 1
			b.ReportAllocs()
			for b.Loop() {
				live.compute(q, g.uses[q])
				if live.live[&points[n-1]] != want {
					b.Fatal("incomplete backedge")
				}
			}
		})
	}
}
