// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/reflectdata"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/obj"
	"slices"
)

// lowerScalarInterfaces replaces a nonescaping interface binding with a local
// copy of its concrete receiver. The regular checker sees every payload,
// argument and concrete method call after the rewrite.
func lowerScalarInterfaces(fn *ir.Func) {
	if fn.Type().HasShape() || fn.IsClosure() {
		return
	}
	slots := make(map[*ir.Name]*ir.Name)
	for i, name := range fn.Dcl {
		if !name.Type().IsInterface() || name.Class != ir.PAUTO || name.Curfn != fn ||
			name.AutoTemp() || name.Addrtaken() || !scalarInterface(name.Type()) {
			continue
		}
		as, ok := name.Defn.(*ir.AssignStmt)
		if !ok || !as.Def || as.X != name {
			continue
		}
		if src := interfaceSource(as.Y, name.Type()); src != nil {
			slots[name] = fn.NewLocal(name.Pos(), typecheck.LookupNum(".ownershipRecv", i), src.Type())
		}
	}
	if len(slots) == 0 {
		return
	}

	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		switch n := n.(type) {
		case *ir.GoDeferStmt:
			// A direct call here would move the receiver evaluation across
			// a call boundary. Leave the entire statement to the verifier.
			return n
		case *ir.Decl:
			if slot := slots[n.X]; slot != nil {
				n.X = slot
			}
		case *ir.AssignStmt:
			name, _ := n.X.(*ir.Name)
			if slot := slots[name]; slot != nil {
				src := interfaceSource(n.Y, name.Type())
				if src == nil || !types.Identical(src.Type(), slot.Type()) {
					reject(n, "interface assignment requires the same concrete scalar type")
					return n
				}
				n.X, n.Y = slot, src
				if n == name.Defn {
					slot.Defn = n
				}
			}
		case *ir.CallExpr:
			if n.Op() == ir.OCALLINTER {
				sel := n.Fun.(*ir.SelectorExpr)
				name, _ := sel.X.(*ir.Name)
				if slot := slots[name]; slot != nil && len(sel.Init()) == 0 {
					n.SetOp(ir.OCALLFUNC)
					n.Fun = typecheck.NewMethodExpr(sel.Pos(), slot.Type(), sel.Selection.Sym)
					n.Args = append(ir.Nodes{slot}, n.Args...)
				}
			}
		}
		ir.EditChildren(n, edit)
		return n
	}
	for i, s := range fn.Body {
		fn.Body[i] = edit(s)
	}

	// Hidden runtime metadata and closure capture lists are not visited by
	// EditChildren. Reject any remaining occurrence before retiring the name.
	var check func(ir.Node) bool
	check = func(n ir.Node) bool {
		switch n := n.(type) {
		case *ir.Name:
			if slots[n] != nil {
				reject(n, "local scalar interface may only be assigned or called directly")
				return true
			}
		case *ir.ClosureExpr:
			for _, v := range n.Func.ClosureVars {
				if slots[v.Canonical()] != nil {
					reject(n, "local scalar interface cannot be captured")
					return true
				}
			}
		}
		return ir.DoChildrenWithHidden(n, check)
	}
	for _, n := range fn.Body {
		if check(n) {
			return
		}
	}
	fn.Dcl = slices.DeleteFunc(fn.Dcl, func(n *ir.Name) bool { return slots[n] != nil })
}

func scalarInterface(t *types.Type) bool {
	if t.Sym() == nil || t.IsEmptyInterface() || t.HasShape() || t.IsFullyInstantiated() {
		return false
	}
	for _, m := range t.AllMethods() {
		if !types.IsExported(m.Sym.Name) && m.Sym.Pkg != types.LocalPkg || m.Type.IsVariadic() || m.Type.NumResults() > 1 {
			return false
		}
		for _, p := range m.Type.ParamsResults() {
			if !scalar(p.Type) {
				return false
			}
		}
	}
	return true
}

// Discard only the frontend's static conversion metadata for this exact pair
// of types. In particular, no dictionary load or initializer disappears.
func interfaceSource(n ir.Node, iface *types.Type) ir.Node {
	conv, ok := n.(*ir.ConvExpr)
	if !ok || conv.Op() != ir.OCONVIFACE || !types.Identical(conv.Type(), iface) ||
		len(conv.Init()) != 0 || conv.ElemRType != nil || conv.ElemElemRType != nil {
		return nil
	}
	t := conv.X.Type()
	if !scalar(t) || t.Sym() == nil || t.HasShape() || t.IsFullyInstantiated() {
		return nil
	}
	staticAddr := func(x ir.Node, sym *obj.LSym) bool {
		p, ok := x.(*ir.AddrExpr)
		if !ok || p.Op() != ir.OADDR || len(p.Init()) != 0 {
			return false
		}
		v, ok := p.X.(*ir.LinksymOffsetExpr)
		return ok && v.Offset_ == 0 && v.Linksym == sym && len(v.Init()) == 0
	}
	if !staticAddr(conv.TypeWord, reflectdata.ITabLsym(t, iface)) ||
		!staticAddr(conv.SrcRType, reflectdata.TypeLinksym(t)) {
		return nil
	}
	return conv.X
}
