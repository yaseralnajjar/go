// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

func boolMap(t *types.Type) bool {
	return t.IsMap() && t.Key().IsBoolean() && scalar(t.Elem()) && !t.HasShape()
}

// A defining make creates a distinct map on every entry to its block.
// Only direct operations on its name are permitted; no map header escapes.
func (c *checker) makeBoolMap(as *ir.AssignStmt, allowOwner bool) {
	p, ok := as.X.(*ir.Name)
	mk, made := as.Y.(*ir.MakeExpr)
	if !ok || !allowOwner || !boolMap(p.Type()) || p.Class != ir.PAUTO || p.Curfn != c.fn ||
		p.IsClosureVar() || p.Addrtaken() || p.Defn != as || c.live[p] != 0 ||
		!made || mk.Op() != ir.OMAKEMAP || len(mk.Init()) != 0 || mk.Len == nil || len(mk.Len.Init()) != 0 || !ir.IsZero(mk.Len) {
		reject(as, "map requires a fresh local make with boolean keys, scalar values, and no capacity hint")
		return
	}
	c.declare(p)
	pkg := typecheck.Target
	if pkg.OwnershipBoolMaps == nil {
		pkg.OwnershipBoolMaps = make(map[*ir.Func][]*ir.Name)
	}
	pkg.OwnershipBoolMaps[c.fn] = append(pkg.OwnershipBoolMaps[c.fn], p)
}

func (c *checker) localBoolMap(v ir.Node) {
	p, ok := v.(*ir.Name)
	if !ok || !boolMap(p.Type()) || p.Curfn != c.fn || p.IsClosureVar() || c.live[p] <= 0 {
		reject(v, "expected an initialized local boolean-key map")
	}
}

func (c *checker) boolMapIndex(idx *ir.IndexExpr) {
	if len(idx.Init()) != 0 {
		reject(idx, "unsupported map index initializer")
		return
	}
	c.localBoolMap(idx.X)
	c.value(idx.Index)
}

// The frontend attaches the comma-ok read to the first result of a
// parallel assignment. Its scalar destinations must have no side effects.
func (c *checker) boolMapRead(n *ir.AssignListStmt) {
	if len(n.Lhs) != 2 {
		reject(n, "unsupported statement "+n.Op().String())
		return
	}
	for _, v := range n.Lhs {
		p, ok := v.(*ir.Name)
		if !ok || !ir.IsBlank(p) && !scalar(p.Type()) {
			reject(n, "unsupported statement "+n.Op().String())
			return
		}
		c.write(p)
	}
	if n.Op() == ir.OAS2MAPR {
		c.boolMapIndex(n.Rhs[0].(*ir.IndexExpr))
		return
	}
	if n.Op() == ir.OAS2 && len(n.Rhs) == 2 {
		if init := n.Rhs[0].Init(); len(init) == 1 && init[0].Op() == ir.OAS2MAPR {
			ir.TakeInit(n.Rhs[0])
			n.PtrInit().Append(c.stmt(init[0], false))
			for _, v := range n.Rhs {
				c.value(v)
			}
			return
		}
	}
	reject(n, "unsupported statement "+n.Op().String())
}
