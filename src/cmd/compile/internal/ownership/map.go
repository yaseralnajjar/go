// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// ScalarMapType reports whether a checked map stores only integer or boolean
// words. Neither of its native representations reads a runtime map descriptor.
func ScalarMapType(t *types.Type) bool {
	return t.IsMap() && scalar(t.Key()) && scalar(t.Elem())
}

func localMapType(t *types.Type) bool {
	if !ScalarMapType(t) {
		return false
	}
	return !t.HasShape() || t.Sym() == nil &&
		(!t.Key().HasShape() || t.Key().IsShape()) &&
		(!t.Elem().HasShape() || t.Elem().IsShape())
}

// A shaped map carries its type descriptor in the hidden dictionary. The
// map operations need only the scalar representations. Discard the metadata
// operand once we prove it reads this local's own, immutable dictionary slot.
func (c *checker) mapMetadata(p ir.Node, rtype *ir.Node) {
	m, ok := p.(*ir.Name)
	if !ok || !m.Type().HasShape() {
		return
	}
	if m.DictIndex == 0 {
		reject(p, "missing local map dictionary index")
		return
	}
	rt := *rtype
	if rt != nil && !ir.Any(rt, func(n ir.Node) bool { return len(n.Init()) != 0 }) &&
		c.mapDictSlot(rt, int64(m.DictIndex)-1) {
		*rtype = nil
		return
	}
	reject(p, "unsupported local map type descriptor")
}

func (c *checker) mapDictSlot(rt ir.Node, slot int64) bool {
	conv, ok := rt.(*ir.ConvExpr)
	if !ok || !conv.OwnershipMapRType() {
		return false
	}
	idx, ok := conv.X.(*ir.IndexExpr)
	if !ok || idx.Op() != ir.OINDEX || idx.Type() != types.Types[types.TUINTPTR] ||
		!ir.IsSmallIntConst(idx.Index) || ir.Int64Val(idx.Index) != slot {
		return false
	}
	deref, ok := idx.X.(*ir.StarExpr)
	if !ok || !deref.Implicit() || !deref.Type().IsArray() || slot >= deref.Type().NumElem() {
		return false
	}
	dict, ok := deref.X.(*ir.Name)
	return ok && dict.Curfn == c.fn && dict.Class == ir.PPARAM && !dict.IsClosureVar() &&
		dict.Sym().Name == typecheck.LocalDictName && c.fn.Type().NumParams() != 0 &&
		c.fn.Type().Param(0).Nname == dict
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
	c.mapMetadata(p, &mk.RType)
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
	c.mapMetadata(idx.X, &idx.RType)
	c.value(idx.Index)
}
