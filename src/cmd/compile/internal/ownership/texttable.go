// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A string table contains only program-lifetime data. Check the
// initializer in its defining package and restrict every package,
// including importers, to operations which cannot change the table.
// A missing definition denotes a zero value or an imported symbol.
func textTable(n ir.Node) bool {
	x, ok := n.(*ir.Name)
	return ok && x.Class == ir.PEXTERN && textTableType(x.Type()) && packageStorage(x)
}

func textTableType(t *types.Type) bool {
	return t != nil && (t.IsArray() || t.IsSlice()) && t.Elem().IsString()
}

func staticTextTable(x *ir.Name) bool {
	if !textTable(x) || x.Embed != nil {
		return false
	}
	if x.Defn == nil {
		return true
	}
	as, ok := x.Defn.(*ir.AssignStmt)
	if !ok || as.X != x || len(as.Init()) != 0 || as.Y == nil || !types.Identical(as.Y.Type(), x.Type()) {
		return false
	}
	op := ir.OARRAYLIT
	if x.Type().IsSlice() {
		op = ir.OSLICELIT
	}
	lit, ok := as.Y.(*ir.CompLitExpr)
	return ok && lit.Op() == op && lit.Prealloc == nil && lit.RType == nil && constantElements(lit)
}

// Check the source and repeat the check before walk. Taking the
// address of a slice element need not mark the variable address-taken.
func textTableUse(fn *ir.Func, x *ir.Name, parent, grand ir.Node, final bool) bool {
	if x.Addrtaken() || x.Sym().Linkname != "" {
		return false
	}
	switch n := parent.(type) {
	case *ir.AssignStmt:
		return n.X == x && n == x.Defn && fn.IsPackageInit() && staticTextTable(x)
	case *ir.UnaryExpr:
		return n.X == x && (n.Op() == ir.OLEN || n.Op() == ir.OCAP)
	case *ir.RangeStmt:
		return n.X == x
	case *ir.CallExpr:
		// Local summaries are available only after the source pass.
		// Keep the call boundary and verify every argument position
		// again once the effects of all callees have been computed.
		target := directTarget(n)
		if target == nil || n.GoDefer || n.DeferAt != nil || n.RType != nil ||
			len(n.KeepAlive) != 0 || len(n.Init()) != 0 || !stringList(x.Type()) ||
			target.Type().Recv() != nil || len(n.Args) != target.Type().NumParams() {
			return false
		}
		seen := false
		for i, arg := range n.Args {
			if arg != x {
				continue
			}
			if !stringList(target.Type().Param(i).Type) {
				return false
			}
			if final && (!n.NoInline || !readsParam(typecheck.Target.OwnershipSummaries[target].ReadOnly, i)) {
				return false
			}
			seen = true
		}
		return seen
	case *ir.IndexExpr:
		if n.Op() != ir.OINDEX || n.X != x || grand == nil {
			return false
		}
		switch g := grand.(type) {
		case *ir.AssignStmt:
			return g.X != n
		case *ir.AssignListStmt:
			return !slices.Contains(g.Lhs, ir.Node(n))
		case *ir.AssignOpStmt:
			return g.X != n
		case *ir.RangeStmt:
			return g.Key != n && g.Value != n
		case *ir.AddrExpr:
			return false
		}
		return true
	}
	return false
}
