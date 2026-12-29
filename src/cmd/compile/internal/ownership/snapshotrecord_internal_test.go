// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Materialize concrete two-link histories independently of the interval
// analysis. Insert a repeated writer in any gap, including before the
// first publication. More insertions than the observed depth cannot
// change whether a read reaches a nil node.
func FuzzSnapshotPaths(f *testing.F) {
	f.Add(uint16(255), uint8(4), uint8(0), uint8(4), uint8(0), uint8(3))
	f.Add(uint16(21), uint8(3), uint8(3), uint8(1), uint8(2), uint8(4))
	f.Add(uint16(3), uint8(0), uint8(1), uint8(0), uint8(1), uint8(0))
	f.Add(uint16(7), uint8(2), uint8(1), uint8(2), uint8(0), uint8(2))
	f.Fuzz(func(t *testing.T, links uint16, count, repeat, early, path, depth uint8) {
		fixed := int(count % 6)
		first := int(early) % (fixed + 1)
		steps := int(depth % 6)
		fields := [2]*types.Field{new(types.Field), new(types.Field)}
		p := recordSnapshot{
			root:     new(ir.Name),
			fixed:    fixed,
			paths:    []snapshotPath{{}},
			versions: []map[*types.Field]ir.Node{nil},
			indices:  make(map[snapshotPath]int),
			stores:   make(map[*ir.AssignStmt]int),
		}
		masks := make([]uint8, fixed)
		for i := range masks {
			masks[i] = uint8(links>>(2*i)) & 3
		}
		if repeat&4 != 0 {
			masks = append(masks, repeat&3)
		}
		for i, mask := range masks {
			values := make(map[*types.Field]ir.Node)
			for j, field := range fields {
				if mask&(1<<j) != 0 {
					values[field] = p.root
				}
			}
			p.versions = append(p.versions, values)
			p.stores[new(ir.AssignStmt)] = i + 1
		}
		slot := 0
		for i := steps - 1; i >= 0; i-- {
			slot = p.intern(snapshotPath{fields[(path>>i)&1], slot})
		}

		type node [2]*node
		push := func(prev *node, mask uint8) *node {
			head := new(node)
			if mask&1 != 0 {
				head[0] = prev
			}
			if mask&2 != 0 {
				head[1] = prev
			}
			return head
		}
		var safe func(*node, int, int) bool
		safe = func(head *node, next, left int) bool {
			if next >= first {
				v := head
				for i := range steps {
					if v == nil {
						return false
					}
					v = v[(path>>i)&1]
				}
			}
			if next < fixed && !safe(push(head, masks[next]), next+1, left) {
				return false
			}
			return left == 0 || len(masks) == fixed || safe(push(head, masks[fixed]), next, left-1)
		}
		want := safe(nil, 0, steps)
		if got := p.defined(slot, snapshotInterval{first, fixed}); got != want {
			t.Fatalf("first %d, fixed %d, masks %v, path %b depth %d: got %v want %v", first, fixed, masks, path, steps, got, want)
		}
	})
}
