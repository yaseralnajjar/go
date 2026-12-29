// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "testing"

// Check order, reachability, cycles and component membership by
// transitive closure. Include duplicate edges and disconnected graphs.
func FuzzFlowComponents(f *testing.F) {
	f.Add([]byte{0, 0, 1, 1, 2, 2, 1, 2, 3, 3, 3})
	f.Add([]byte{1, 0, 1, 0, 1, 1, 2, 2, 3, 3, 2, 4, 4})
	f.Add([]byte{0})
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) == 0 {
			return
		}
		const n = 32
		var reach [n]uint32
		root := int(b[0] % n)
		edges := make(map[int][]int)
		for i := 1; i+1 < min(513, len(b)); i += 2 {
			from, to := int(b[i]%n), int(b[i+1]%n)
			edges[from] = append(edges[from], to)
			reach[from] |= 1 << to
		}
		for k := range n {
			for i := range n {
				if reach[i]&(1<<k) != 0 {
					reach[i] |= reach[k]
				}
			}
		}
		var order [n]int
		at := 0
		visitComponents([]int{root}, edges, func(i int) int { return i }, func(part []int, cyclic bool) {
			at++
			if len(part) == 0 {
				t.Fatal("empty component")
			}
			for _, i := range part {
				if order[i] != 0 || cyclic != (reach[i]&(1<<i) != 0) {
					t.Fatalf("invalid component %v (cyclic=%v) for %v", part, cyclic, edges)
				}
				order[i] = at
			}
		})
		for i := range n {
			if (order[i] != 0) != (i == root || reach[root]&(1<<i) != 0) {
				t.Fatalf("reachability of %d from %d in %v", i, root, edges)
			}
			if order[i] == 0 {
				continue
			}
			for j := range n {
				if reach[i]&(1<<j) != 0 && (order[i] < order[j] || (order[i] == order[j]) != (reach[j]&(1<<i) != 0)) {
					t.Fatalf("order of %d and %d in %v: %v", i, j, edges, order)
				}
			}
		}
	})
}
