// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"maps"
	"testing"

	"cmd/compile/internal/ir"
)

// Model two independent owners with three copies apiece. A failed
// proof for one copy must restore every potential move of that owner,
// without losing existing obligations or adding checks to another group.
func FuzzSharedCopyCalls(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 0x10})
	f.Add([]byte{0, 1, 2, 0x42, 3, 4, 5})
	f.Add([]byte{0x80, 0x11, 0x22, 0x33, 0x44, 0x55})
	f.Fuzz(func(t *testing.T, data []byte) {
		var roots [2]ir.Name
		var loans [6]reborrow
		var failed [2]bool
		var want [6]map[borrowSite]bool
		s := make(sharedCopies)
		for i := range loans {
			c := &loans[i]
			c.place.root = &roots[i/3]
			c.reads = map[borrowSite]bool{{index: -1}: true}
			want[i] = maps.Clone(c.reads)
			s[c] = sharedUse{crosses: i%3 != 2}
		}
		for _, b := range data[:min(48, len(data))] {
			i := int(b&15) % len(loans)
			c := &loans[i]
			v := new(ir.Name)
			call := new(ir.CallExpr)
			call.Args = ir.Nodes{v, new(ir.Name), v}
			store := &borrowStore{borrowCall: borrowCall{call, v}, point: new(flowPoint)}
			switch b >> 4 {
			case 1:
				store.call = nil // definite store
			case 2:
				store.point = nil
			case 3:
				store.arg = new(ir.Name) // disappeared during rewriting
			case 4:
				c.overlap = true
			case 5:
				store.arg = nil
			default:
				want[i][borrowSite{call, v, 0}] = true
				want[i][borrowSite{call, v, 2}] = true
				c.addStores(store, store)
				continue
			}
			c.addStores(store, store)
			failed[i/3] = true
		}
		s.resolve()
		for i := range loans {
			c := &loans[i]
			if failed[i/3] {
				if c.needed || i%3 != 2 && !c.overlap || len(c.reads) != 1 || !c.reads[borrowSite{index: -1}] {
					t.Fatalf("copy %d: did not roll back", i)
				}
			} else if !c.needed || c.overlap || !maps.Equal(c.reads, want[i]) {
				t.Fatalf("copy %d: missing or extraneous read proof", i)
			}
		}
	})
}
