// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/objabi"
	"go/constant"
	"slices"
)

// A string list lends its immutable elements to a synchronous reader.
// Keep these headers separate from pointer-free slice storage.
func stringList(t *types.Type) bool {
	return t != nil && t.IsSlice() && t.Elem() == types.Types[types.TSTRING]
}

// Only a defining positional literal can introduce a local list. Each
// use of the list also reads the storage behind all of its elements.
func listRoots(fn *ir.Func, roots map[*ir.Name]*ir.Name) map[*ir.Name][]*ir.Name {
	if len(roots) == 0 {
		return nil
	}
	var lists map[*ir.Name][]*ir.Name
	for _, x := range fn.Dcl {
		if x.Class != ir.PAUTO || x.Curfn != fn || !stringList(x.Type()) {
			continue
		}
		as, ok := x.Defn.(*ir.AssignStmt)
		if !ok || !as.Def || as.X != x {
			continue
		}
		lit, ok := as.Y.(*ir.CompLitExpr)
		if !ok || lit.Op() != ir.OSLICELIT {
			continue
		}
		for _, item := range lit.List {
			name, _ := item.(*ir.Name)
			if root := roots[name]; root != nil {
				if lists == nil {
					lists = make(map[*ir.Name][]*ir.Name)
				}
				lists[x] = append(lists[x], root)
			}
		}
	}
	return lists
}

// Check every reference, including hidden operands. In particular, no
// element address, reslice, destination or captured header can escape.
func checkStringLists(fn *ir.Func) {
	if !slices.ContainsFunc(fn.Dcl, func(x *ir.Name) bool { return stringList(x.Type()) }) {
		return
	}
	var visit func(ir.Node, ir.Node, ir.Node) bool
	visit = func(n, parent, grand ir.Node) bool {
		if x, ok := n.(*ir.Name); ok && x.Op() == ir.ONAME && stringList(x.Type()) && !ir.IsBlank(x) {
			if x.Curfn != fn || x.IsClosureVar() || x.Addrtaken() || !listUse(x, parent, grand) {
				reject(x, "string list requires a read-only local or parameter")
			}
			return false
		}
		return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return visit(child, n, parent) })
	}
	for _, stmt := range fn.Body {
		visit(stmt, fn, nil)
	}
}

// A direct comparison, byte copy or concatenation finishes while
// the list is live. Give a stored or returned element independent
// storage. The normal snapshot inference then handles every later use.
func copyListElements(fn *ir.Func) {
	if !slices.ContainsFunc(fn.Dcl, func(x *ir.Name) bool { return stringList(x.Type()) }) {
		return
	}
	ir.VisitList(fn.Body, func(n ir.Node) {
		var v *ir.Node
		switch x := n.(type) {
		case *ir.AssignStmt:
			if x.Def && x.Y != nil && x.X.Op() == ir.ONAME && !ir.IsBlank(x.X) {
				v = &x.Y
			}
		case *ir.ReturnStmt:
			if len(x.Results) == 1 && freshStringType(fn.Type()) {
				v = &x.Results[0]
			}
		}
		if v == nil {
			return
		}
		idx, ok := (*v).(*ir.IndexExpr)
		if ok && idx.Op() == ir.OINDEX && stringList(idx.X.Type()) && len(idx.Init()) == 0 {
			*v = copyString(idx)
		}
	})
}

func listUse(x *ir.Name, parent, grand ir.Node) bool {
	switch n := parent.(type) {
	case *ir.Decl:
		return n.X == x
	case *ir.AssignStmt:
		return n.X == x && listDefinition(n, x)
	case *ir.BinaryExpr:
		return (n.Op() == ir.OEQ || n.Op() == ir.ONE) && (ir.IsNil(n.X) || ir.IsNil(n.Y))
	case *ir.IndexExpr:
		if n.Op() != ir.OINDEX || n.X != x || grand == nil {
			return false
		}
		if spreadSource(grand, n) {
			return true
		}
		switch grand.Op() {
		case ir.OLEN, ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE, ir.OADDSTR, ir.OCOPY:
			return true
		}
	case *ir.RangeStmt:
		return n.X == x
	case *ir.UnaryExpr:
		return n.Op() == ir.OLEN || n.Op() == ir.OCAP
	case *ir.CallExpr:
		return directTarget(n) != nil && !n.GoDefer && slices.Contains(n.Args, ir.Node(x))
	}
	return false
}

func (c *checker) listLiteral(v ir.Node) {
	if conv, ok := v.(*ir.ConvExpr); ok && conv.Op() == ir.OCONVNOP && len(conv.Init()) == 0 && ir.IsNil(conv.X) && len(conv.X.Init()) == 0 {
		return // []string(nil)
	}
	lit, ok := v.(*ir.CompLitExpr)
	if !ok || lit.Op() != ir.OSLICELIT || len(lit.Init()) != 0 || lit.Len != int64(len(lit.List)) ||
		lit.Len > int64(objabi.StackNosplit(false))/lit.Type().Elem().Size() {
		reject(v, "string list requires a bounded positional literal")
		return
	}
	for _, item := range lit.List {
		if item.Op() != ir.ONAME && !ir.IsConst(item, constant.String) {
			reject(item, "bind a string list element before use")
			continue
		}
		c.value(item)
	}
}

func listDefinition(n *ir.AssignStmt, x *ir.Name) bool {
	return n.Y == nil && x.Defn == nil || n.Def && x.Defn == n
}

func (c *checker) bindList(n *ir.AssignStmt, allowOwner bool) {
	x, ok := n.X.(*ir.Name)
	if !ok || !allowOwner || x.Class != ir.PAUTO || x.Curfn != c.fn || !listDefinition(n, x) {
		reject(n, "string list needs a local literal")
		return
	}
	if n.Y != nil && !ir.IsNil(n.Y) {
		c.listLiteral(n.Y)
	}
	if lit, ok := n.Y.(*ir.CompLitExpr); ok {
		c.setExtent(x, extent{lit.Len, lit.Len})
	}
	c.declare(x)
}

func (c *checker) listArgument(n *ir.CallExpr, fn *ir.Func, i int, deferred bool) {
	a := n.Args[i]
	if deferred || n.GoDefer || directTarget(n) != fn || len(a.Init()) != 0 ||
		!c.functions[fn] && !readsParam(typecheck.Target.OwnershipSummaries[fn].ReadOnly, i) {
		reject(a, "string list requires an immediate checked read-only call")
		return
	}
	switch a.Op() {
	case ir.ONIL:
	case ir.ONAME:
		c.owner(a)
	default:
		c.listLiteral(a)
	}
}

func (c *checker) rangeList(n *ir.RangeStmt) {
	x, ok := n.X.(*ir.Name)
	if !ok || n.Label != nil || n.Prealloc != nil || n.KeyTypeWord != nil || n.ValueTypeWord != nil || n.KeySrcRType != nil || n.ValueSrcRType != nil {
		reject(n, "range requires a named string list")
		return
	}
	c.owner(x)
	for i, dst := range []ir.Node{n.Key, n.Value} {
		if dst == nil || ir.IsBlank(dst) {
			continue
		}
		p, ok := dst.(*ir.Name)
		if !ok || !n.Def || p.Defn != n || p.Class != ir.PAUTO || p.Curfn != c.fn || p.Addrtaken() || p.IsClosureVar() ||
			i == 0 && p.Type() != types.Types[types.TINT] || i == 1 && c.stringRoots[p] != p {
			reject(n, "string list range requires fresh iteration variables")
			return
		}
	}
	c.loop(n, nil, x)
}
