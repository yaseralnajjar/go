// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A cursor is valid only while the local table is stable. A map cannot
// be aliased or passed to a call, so checking its defining name suffices.
func (c *checker) mapMutation(m ir.Node) {
	for _, loop := range c.loops {
		if loop.rangeRoot == m {
			reject(m, "map mutation during iteration")
			return
		}
	}
}

func (c *checker) rangeMap(n *ir.RangeStmt) {
	m, ok := n.X.(*ir.Name)
	if !ok || !localMapType(m.Type()) || n.Label != nil || n.Prealloc != nil ||
		n.KeyTypeWord != nil || n.ValueTypeWord != nil || n.KeySrcRType != nil || n.ValueSrcRType != nil {
		reject(n, "range requires a supported local map")
		return
	}
	c.localMap(m)
	c.mapMetadata(m, &n.RType)
	for i, dst := range []ir.Node{n.Key, n.Value} {
		if dst == nil || ir.IsBlank(dst) {
			continue
		}
		want := m.Type().Key()
		if i == 1 {
			want = m.Type().Elem()
		}
		x, ok := dst.(*ir.Name)
		if !ok || !n.Def || x.Defn != n || x.Class != ir.PAUTO || x.Curfn != c.fn || x.Addrtaken() ||
			x.IsClosureVar() || !types.Identical(x.Type(), want) {
			reject(n, "map range requires fresh local iteration variables")
			return
		}
		if want.IsPtr() {
			// The index and payload slots stay put. This iteration
			// lends one pointee, without exporting its identity.
			if !projectedUses(n.Body, map[*ir.Name]bool{x: true}, true) || entryConflict(n.Body, x, m) != nil {
				reject(n, "map range requires exclusive scalar projections of the borrowed entry")
				return
			}
			c.live[x] = -1
			defer delete(c.live, x)
			continue
		}
		if want.IsString() && c.stringRoots[x] != x {
			reject(n, "missing borrow for map iteration key")
			return
		}
		c.write(x)
	}
	c.loop(n, nil, m)
}
