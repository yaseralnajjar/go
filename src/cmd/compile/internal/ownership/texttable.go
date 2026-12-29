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
	return ok && x != nil && x.Class == ir.PEXTERN && textTableType(x.Type()) && packageStorage(x)
}

// tableLoans records local string slice headers borrowed from a package
// table. The headers can have different bounds, but the backing strings
// share one program lifetime. Reconstruct this set before walk rather
// than trusting the pre-inlining result.
type tableLoans map[*ir.Name]bool

// Follow only fresh bindings. Cache each path so a long chain of views
// takes linear time even when declarations appear in reverse order.
func collectTableLoans(fn *ir.Func) tableLoans {
	var loans tableLoans
	var path []*ir.Name
	for _, x := range fn.Dcl {
		if x.Class != ir.PAUTO || !stringList(x.Type()) {
			continue
		}
		path = path[:0]
		for x != nil && x.Class == ir.PAUTO && x.Curfn == fn && !x.IsClosureVar() && !x.AutoTemp() {
			if _, seen := loans[x]; seen {
				break
			}
			as, ok := x.Defn.(*ir.AssignStmt)
			if !ok || as.X != x || !listBinding(as, as.Y) {
				break
			}
			next := listSource(as.Y)
			if next == nil {
				break
			}
			if loans == nil {
				loans = make(tableLoans)
			}
			loans[x] = false // a cycle cannot establish a loan
			path = append(path, x)
			x = next
		}
		if loans[x] || textTable(x) {
			for _, name := range path {
				loans[name] = true
			}
		}
	}
	return loans
}

func (loans tableLoans) table(n ir.Node) bool {
	x, ok := n.(*ir.Name)
	return ok && (loans[x] || textTable(x))
}

// A slice expression can also be consumed directly by a reader or range.
// Its endpoints still require the same proof as a local string list view.
func (loans tableLoans) view(n ir.Node) bool {
	if s, ok := n.(*ir.SliceExpr); ok {
		return loans.table(listSource(s))
	}
	return loans.table(n)
}

// Check even invalid package declarations, including address-taken ones.
func (loans tableLoans) check(x *ir.Name) bool {
	return x.Class == ir.PEXTERN && textTableType(x.Type()) || loans[x]
}

func textTableType(t *types.Type) bool {
	return t != nil && (t.IsArray() || t.IsSlice()) && t.Elem().IsString()
}

// Immutable tables must have constant data or an implicit zero value.
func staticTable(x *ir.Name) bool {
	if !immutableTable(x) || x.Embed != nil {
		return false
	}
	if x.Defn == nil {
		return true
	}
	as, ok := x.Defn.(*ir.AssignStmt)
	if !ok || as.X != x || len(as.Init()) != 0 || as.Y == nil || !types.Identical(as.Y.Type(), x.Type()) {
		return false
	}
	if staticBytes(as.Y) {
		return true
	}
	op := ir.OARRAYLIT
	if x.Type().IsSlice() {
		op = ir.OSLICELIT
	}
	lit, ok := as.Y.(*ir.CompLitExpr)
	return ok && lit.Op() == op && lit.Prealloc == nil && lit.RType == nil && staticElements(lit, rowTable(x))
}

// Check the source and repeat the check before walk. Taking the
// address of a slice element need not mark the variable address-taken.
func (loans tableLoans) use(fn *ir.Func, x *ir.Name, parent, grand ir.Node, final bool) bool {
	if x.Addrtaken() || x.Sym().Linkname != "" {
		return false
	}
	switch n := parent.(type) {
	case *ir.Decl:
		return x.Class == ir.PAUTO && n.X == x && x.Curfn == fn
	case *ir.AssignStmt:
		if n.X != x {
			return loans.binding(fn, n, x)
		}
		if x.Class == ir.PAUTO {
			return loans.binding(fn, n, n.Y)
		}
		return n == x.Defn && fn.IsPackageInit() && staticTable(x)
	case *ir.SliceExpr:
		if listSource(n) != x || final && !n.Bounded() {
			return false
		}
		switch g := grand.(type) {
		case *ir.AssignStmt:
			return loans.binding(fn, g, n)
		case *ir.CallExpr:
			return tableCall(g, n, final)
		case *ir.RangeStmt:
			return g.X == n
		}
		return false
	case *ir.UnaryExpr:
		return n.X == x && (n.Op() == ir.OLEN || n.Op() == ir.OCAP)
	case *ir.RangeStmt:
		return n.X == x
	case *ir.CallExpr:
		return tableCall(n, x, final)
	case *ir.IndexExpr:
		return tableIndexRead(x, n, grand)
	}
	return false
}

func tableIndexRead(x *ir.Name, n *ir.IndexExpr, grand ir.Node) bool {
	if n.Op() != ir.OINDEX || n.X != x {
		return false
	}
	return tableValueRead(n, grand)
}

func tableValueRead(n, grand ir.Node) bool {
	if grand == nil {
		return false
	}
	switch g := grand.(type) {
	case *ir.AssignStmt:
		return g.X != n
	case *ir.AssignListStmt:
		return !slices.Contains(g.Lhs, n)
	case *ir.AssignOpStmt:
		return g.X != n
	case *ir.RangeStmt:
		return g.Key != n && g.Value != n
	case *ir.AddrExpr:
		return false
	}
	return true
}

func (loans tableLoans) binding(fn *ir.Func, as *ir.AssignStmt, v ir.Node) bool {
	if !listBinding(as, v) || !loans.table(as.X) {
		return false
	}
	x := as.X.(*ir.Name)
	return x.Curfn == fn && !x.Addrtaken()
}

func tableCall(n *ir.CallExpr, v ir.Node, final bool) bool {
	// Local summaries are available only after the source pass.
	// Keep the call boundary and verify every argument position
	// again once the effects of all callees have been computed.
	target := directTarget(n)
	if target == nil || n.GoDefer || n.DeferAt != nil || n.RType != nil ||
		len(n.KeepAlive) != 0 || len(n.Init()) != 0 ||
		target.Type().Recv() != nil || len(n.Args) != target.Type().NumParams() {
		return false
	}
	list := stringList(v.Type())
	if !list && (!v.Type().IsSlice() || !scalar(v.Type().Elem()) || target.Sym().Linkname != "" ||
		target.Type().IsVariadic() || n.IsDDD || !plainResults(target.Type())) {
		return false
	}
	seen := false
	for i, arg := range n.Args {
		if arg != v {
			continue
		}
		t := target.Type().Param(i).Type
		if list && !stringList(t) || !list && !types.Identical(t, v.Type()) {
			return false
		}
		if final && (!n.NoInline || !readsParam(typecheck.Target.OwnershipSummaries[target].ReadOnly, i)) {
			return false
		}
		seen = true
	}
	return seen
}

// PermanentMapKey reports whether a string map may keep the key bytes
// without copying them. Check the operand that survived ordering. A local
// or parameter can also designate shorter-lived storage, even when its
// initial value came from an immutable table.
func PermanentMapKey(n ir.Node) bool {
	if n.Op() == ir.OLITERAL {
		return true
	}
	idx, ok := n.(*ir.IndexExpr)
	return ok && idx.Op() == ir.OINDEX && textTable(idx.X)
}
