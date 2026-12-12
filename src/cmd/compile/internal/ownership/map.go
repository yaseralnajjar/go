// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

func localMapType(t *types.Type) bool {
	return t.IsMap() && scalar(t.Key()) && scalar(t.Elem()) && !t.HasShape()
}

// A defining make creates a distinct map on every entry to its block.
// Only direct operations on its name are permitted; no map header escapes.
func (c *checker) makeLocalMap(as *ir.AssignStmt, allowOwner bool) {
	p, ok := as.X.(*ir.Name)
	mk, made := as.Y.(*ir.MakeExpr)
	if !ok || !allowOwner || !localMapType(p.Type()) || p.Class != ir.PAUTO || p.Curfn != c.fn ||
		p.IsClosureVar() || p.Addrtaken() || p.Defn != as || c.live[p] != 0 ||
		!made || mk.Op() != ir.OMAKEMAP || len(mk.Init()) != 0 || mk.Len == nil || len(mk.Len.Init()) != 0 || !ir.IsZero(mk.Len) {
		reject(as, "map requires a fresh local make with scalar keys and values, and no capacity hint")
		return
	}
	c.declare(p)
	if p.Type().Key().IsInteger() {
		c.heap = append(c.heap, p)
	}
	pkg := typecheck.Target
	if pkg.OwnershipMaps == nil {
		pkg.OwnershipMaps = make(map[*ir.Func][]*ir.Name)
	}
	pkg.OwnershipMaps[c.fn] = append(pkg.OwnershipMaps[c.fn], p)
}

func (c *checker) localMap(v ir.Node) {
	p, ok := v.(*ir.Name)
	if !ok || !localMapType(p.Type()) || p.Curfn != c.fn || p.IsClosureVar() || c.live[p] <= 0 {
		reject(v, "expected an initialized local map")
	}
}

func (c *checker) mapIndex(idx *ir.IndexExpr) {
	if len(idx.Init()) != 0 {
		reject(idx, "unsupported map index initializer")
		return
	}
	c.localMap(idx.X)
	c.value(idx.Index)
}
