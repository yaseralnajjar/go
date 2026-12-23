// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "math"

// visitComponents visits reachable strongly connected components in reverse
// topological order, using the low-link walk of ir.VisitFuncsBottomUp.
// The callback receives a temporary slice. A singleton is cyclic only
// when it has an edge to itself.
func visitComponents[N comparable, E any](roots []N, edges map[N][]E, target func(E) N, visit func([]N, bool)) {
	var stack []N
	id := make(map[N]int, len(edges))
	var walk func(N) int
	walk = func(v N) int {
		if n := id[v]; n != 0 {
			return n
		}
		n := len(id) + 1
		id[v] = n
		base := len(stack)
		stack = append(stack, v)
		low := n + 1
		for _, e := range edges[v] {
			low = min(low, walk(target(e)))
		}
		if low >= n {
			part := stack[base:]
			visit(part, low == n)
			for _, x := range part {
				id[x] = math.MaxInt
			}
			stack = stack[:base]
		}
		return low
	}
	for _, root := range roots {
		walk(root)
	}
}
