// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A cursor is valid only while the table is stable. Multiple borrowers
// may iterate over the same map. The call graph propagates an exclusive
// borrow back to the caller for every write through a parameter.
func (c *checker) mapMutation(m ir.Node) {
	if p, ok := m.(*ir.Name); ok && p.Class == ir.PPARAM {
		if p.Type().Key().IsPtr() {
			reject(m, "borrowed pointer-key map is read-only")
			return
		}
		c.effects.pass(p, nil)
	}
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
	if m.Type().Key().IsPtr() && n.Key != nil && !ir.IsBlank(n.Key) {
		reject(n, "cannot recover a pointer from a borrowed map key")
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
			c.entryLoans = append(c.entryLoans, entryBinding{n, x, m})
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

// clearRange recognizes the same deletion idiom as walk.isMapClear.
// A loop reduced to clear has no outstanding cursor, even at -N. It
// still needs exclusive access, including in a nested loop.
func (c *checker) clearRange(n *ir.RangeStmt) ir.Node {
	m, ok := n.X.(*ir.Name)
	if !ok || !localMapType(m.Type()) || n.Label != nil || n.Prealloc != nil || !n.Def ||
		n.Value != nil || len(n.Body) != 1 || len(n.Init()) != 1 || n.KeyTypeWord != nil ||
		n.ValueTypeWord != nil || n.KeySrcRType != nil || n.ValueSrcRType != nil {
		return nil
	}
	k, ok := n.Key.(*ir.Name)
	if !ok || k.Class != ir.PAUTO || k.Curfn != c.fn || k.Addrtaken() || k.Defn != n ||
		!types.Identical(k.Type(), m.Type().Key()) || !types.IsReflexive(k.Type()) {
		return nil
	}
	decl, ok := n.Init()[0].(*ir.Decl)
	if !ok || decl.X != k || len(decl.Init()) != 0 {
		return nil
	}
	del, ok := n.Body[0].(*ir.CallExpr)
	if !ok || del.Op() != ir.ODELETE || len(del.Init()) != 0 || len(del.Args) != 2 ||
		del.Args[0] != m || del.Args[1] != k {
		return nil
	}
	c.localMap(m)
	c.mapMetadata(m, &n.RType)
	c.mapMetadata(m, &del.RType)
	c.mapMutation(m)
	return typecheck.Stmt(ir.NewUnaryExpr(n.Pos(), ir.OCLEAR, m))
}
