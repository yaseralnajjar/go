// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// A private chain is a sequence of scalar values if the only links ever
// created point to the previous head. Store the oldest value first. The
// backing slice owns the entire sequence, so dropping a deep chain needs
// neither a recursive walk nor a work stack. No node address may escape.
type chain struct {
	head, values *ir.Name
	link, data   *types.Field
}

func chainRoot(x *ir.Name) *chain {
	t := x.Type()
	if t == nil || !t.IsPtr() || t.HasShape() || !t.Elem().IsStruct() || t.Elem().NumFields() != 2 ||
		x.Class != ir.PAUTO || x.IsClosureVar() || x.AutoTemp() || x.Addrtaken() || x.Curfn != ir.CurFunc {
		return nil
	}
	a, b := t.Elem().Field(0), t.Elem().Field(1)
	if scalar(a.Type) {
		a, b = b, a
	}
	if !types.Identical(a.Type, t) || !scalar(b.Type) || a.Sym.IsBlank() || b.Sym.IsBlank() {
		return nil
	}
	sym := typecheck.LookupNum(".ownershipChain", len(x.Curfn.Dcl))
	values := x.Curfn.NewLocal(x.Pos(), sym, types.NewSlice(b.Type))
	return &chain{head: x, values: values, link: a, data: b}
}

func (c *chain) length(pos src.XPos) ir.Node {
	return typecheck.Expr(ir.NewUnaryExpr(pos, ir.OLEN, c.values))
}

func (c *chain) last(pos src.XPos) ir.Node {
	return typecheck.Expr(ir.NewBinaryExpr(pos, ir.OSUB, c.length(pos), ir.NewInt(pos, 1)))
}

// Return the push operand only when the literal transfers the entire old
// head. The link expression is just a name, with no intervening effects.
func (c *chain) push(rhs ir.Node) ir.Node {
	ptr, ok := rhs.(*ir.AddrExpr)
	if !ok || ptr.Op() != ir.OPTRLIT || len(ptr.Init()) != 0 {
		return nil
	}
	lit, ok := ptr.X.(*ir.CompLitExpr)
	if !ok || lit.Op() != ir.OSTRUCTLIT || len(lit.Init()) != 0 {
		return nil
	}
	var value ir.Node
	var linked bool
	for _, elt := range lit.List {
		kv, ok := elt.(*ir.StructKeyExpr)
		if !ok || len(kv.Init()) != 0 {
			return nil
		}
		switch kv.Field {
		case c.link:
			linked = kv.Value == c.head
		case c.data:
			value = kv.Value
		default:
			return nil
		}
	}
	if !linked {
		return nil
	}
	if value == nil {
		return ir.NewZero(rhs.Pos(), c.data.Type)
	}
	return value
}

func lowerChains(fn *ir.Func) {
	if fn.IsClosure() || fn.Dupok() || fn.Type().HasShape() {
		return
	}
	var roots map[*ir.Name]*chain
	for _, s := range fn.Body {
		a, ok := s.(*ir.AssignStmt)
		if !ok || a.Y != nil {
			continue
		}
		x, ok := a.X.(*ir.Name)
		if !ok {
			continue
		}
		if c := chainRoot(x); c != nil {
			if roots == nil {
				roots = make(map[*ir.Name]*chain)
			}
			roots[x] = c
		}
	}
	if len(roots) == 0 {
		return
	}
	root := func(n ir.Node) *chain { x, _ := n.(*ir.Name); return roots[x] }
	var edit func(ir.Node) ir.Node
	edit = func(node ir.Node) ir.Node {
		pos := node.Pos()
		switch n := node.(type) {
		case *ir.Decl:
			if c := roots[n.X]; c != nil && len(n.Init()) == 0 {
				return ir.NewBlockStmt(pos, nil)
			}
		case *ir.ClosureExpr:
			for _, v := range n.Func.ClosureVars {
				if roots[v.Canonical()] != nil {
					reject(n, "a chain head cannot be captured")
				}
			}
		case *ir.Name:
			if roots[n] != nil {
				reject(n, "a chain requires exclusive access through its head")
			}
			return n
		case *ir.AssignStmt:
			c := root(n.X)
			if c == nil {
				break
			}
			if n.Y == nil {
				for _, init := range n.Init() {
					if d, ok := init.(*ir.Decl); !ok || d.X != c.head || len(d.Init()) != 0 {
						reject(init, "unsupported chain initializer")
					}
				}
				decl := ir.NewAssignStmt(pos, c.values, ir.NewNilExpr(pos, c.values.Type()))
				decl.Def = true
				decl.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, c.values))
				c.values.Defn = decl
				return typecheck.Stmt(decl)
			}
			if len(n.Init()) != 0 || len(n.Y.Init()) != 0 {
				break
			}
			var rhs ir.Node
			switch v := n.Y.(type) {
			case *ir.NilExpr:
				rhs = ir.NewSliceExpr(pos, ir.OSLICE, c.values, nil, ir.NewInt(pos, 0), nil)
			case *ir.SelectorExpr:
				if v.Op() == ir.ODOTPTR && v.X == c.head && v.Selection == c.link {
					rhs = ir.NewSliceExpr(pos, ir.OSLICE, c.values, nil, c.last(pos), nil)
				}
			case *ir.AddrExpr:
				if value := c.push(v); value != nil {
					rhs = ir.NewCallExpr(pos, ir.OAPPEND, nil, ir.Nodes{c.values, edit(value)})
				}
			}
			if rhs != nil {
				return typecheck.Stmt(ir.NewAssignStmt(pos, c.values, rhs))
			}
		case *ir.BinaryExpr:
			if (n.Op() == ir.OEQ || n.Op() == ir.ONE) && len(n.Init()) == 0 {
				x, y := n.X, n.Y
				if ir.IsNil(x) {
					x, y = y, x
				}
				if c := root(x); c != nil && ir.IsNil(y) && len(y.Init()) == 0 {
					test := typecheck.Expr(ir.NewBinaryExpr(pos, n.Op(), c.length(pos), ir.NewInt(pos, 0)))
					test.SetType(n.Type())
					return test
				}
			}
		case *ir.SelectorExpr:
			if c := root(n.X); c != nil && n.Op() == ir.ODOTPTR && n.Selection == c.data && len(n.Init()) == 0 {
				return typecheck.Expr(ir.NewIndexExpr(pos, c.values, c.last(pos)))
			}
		case *ir.AddrExpr:
			if ir.Any(n.X, func(v ir.Node) bool { return root(v) != nil }) {
				reject(n, "a chain node cannot be addressed")
			}
		}
		ir.EditChildrenWithHidden(node, edit)
		return node
	}
	for i, n := range fn.Body {
		fn.Body[i] = edit(n)
	}
}
