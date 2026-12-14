// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"testing"
)

// Compare the compiler worklists with transitive closure on small
// graphs. Include disconnected cycles and cycles with a second entry.
func FuzzProtectedHelpers(f *testing.F) {
	f.Add(byte(1), byte(7), []byte{2, 4, 1})
	f.Add(byte(1), byte(7), []byte{1, 4, 2})
	f.Add(byte(1), byte(7), []byte{2, 1, 2})
	f.Add(byte(5), byte(3), []byte{2, 1, 2})
	f.Fuzz(func(t *testing.T, entries, eligible byte, rows []byte) {
		n := min(len(rows), 8)
		var fn [8]ir.Func
		var reach [8]byte
		var roots []*ir.Func
		allowed := make(map[*ir.Func]bool)
		edges := make(map[*ir.Func][]*ir.Func)
		for i := range n {
			if entries&(1<<i) != 0 {
				roots = append(roots, &fn[i])
			}
			if eligible&(1<<i) != 0 {
				allowed[&fn[i]] = true
			}
			reach[i] = rows[i] | 1<<i
			for j := range n {
				if rows[i]&(1<<j) != 0 {
					edges[&fn[i]] = append(edges[&fn[i]], &fn[j])
				}
			}
		}
		for k := range n {
			for i := range n {
				if reach[i]&(1<<k) != 0 {
					reach[i] |= reach[k]
				}
			}
		}
		var reachable byte
		for i := range n {
			if entries&(1<<i) != 0 {
				reachable |= reach[i]
			}
		}
		want := reachable & eligible
		for i := range n {
			if reachable&eligible&(1<<i) == 0 {
				want &^= reach[i]
			}
		}
		got := protectedSet(roots, allowed, edges)
		for i := range n {
			if got[&fn[i]] != (want&(1<<i) != 0) {
				t.Fatalf("entries %08b allowed %08b graph %08b: helper %d protected=%t, want mask %08b", entries, eligible, rows[:n], i, got[&fn[i]], want)
			}
		}
	})
}
