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

// A private chain is a sequence of pointer-free records if the only links ever
// created point to the previous head. Store the oldest value first. The
// backing slice owns the entire sequence, so dropping a deep chain needs
// neither a recursive walk nor a work stack. No node address may escape.
type chain struct {
	head, values *ir.Name
	link, data   *types.Field
	fields       map[*types.Field]*types.Field
}

func chainRoot(x *ir.Name) *chain {
	t := x.Type()
	if t == nil || !t.IsPtr() || t.HasShape() || !t.Elem().IsStruct() || t.Elem().NumFields() < 2 ||
		x.Class != ir.PAUTO || x.IsClosureVar() || x.AutoTemp() || x.Addrtaken() || x.Curfn != ir.CurFunc {
		return nil
	}
	c := &chain{head: x}
	var fields []*types.Field
	for _, f := range t.Elem().Fields() {
		switch {
		case f.Sym == nil || f.Sym.IsBlank():
			return nil
		case scalar(f.Type):
			fields = append(fields, f)
		case c.link == nil && types.Identical(f.Type, t):
			c.link = f
		default:
			return nil
		}
	}
	if c.link == nil {
		return nil
	}
	var elem *types.Type
	if len(fields) == 1 {
		c.data = fields[0]
		elem = c.data.Type
	} else {
		elem = c.payload(fields)
		if elem == nil {
			return nil
		}
	}
	sym := typecheck.LookupNum(".ownershipChain", len(x.Curfn.Dcl))
	c.values = x.Curfn.NewLocal(x.Pos(), sym, types.NewSlice(elem))
	return c
}

// Keep the payload together. Reloading the old head during a push must
// see every old field, including when an argument has side effects.
// The new fields have their own offsets, independent of the original
// recursive record.
func (c *chain) payload(fields []*types.Field) *types.Type {
	c.fields = make(map[*types.Field]*types.Field, len(fields))
	var members []*types.Field
	for _, f := range fields {
		m := types.NewField(f.Pos, f.Sym, f.Type)
		c.fields[f] = m
		members = append(members, m)
	}
	elem := types.NewStruct(members)
	types.CalcSize(elem)
	if !appendElement(elem) {
		return nil
	}
	return elem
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
	var members ir.Nodes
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
			f := c.fields[kv.Field]
			if f == nil {
				return nil
			}
			members = append(members, ir.NewStructKeyExpr(kv.Pos(), f, kv.Value))
		}
	}
	if !linked {
		return nil
	}
	if c.fields != nil {
		return typecheck.Expr(ir.NewCompLitExpr(rhs.Pos(), ir.OCOMPLIT, c.values.Type().Elem(), members))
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
		case *ir.ForStmt:
			if len(n.Init()) == 1 {
				if init, ok := n.Init()[0].(*ir.AssignStmt); ok {
					if c := root(init.Y); c != nil {
						if body := c.traversal(n, init); body != nil {
							return edit(body)
						}
					}
				}
			}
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
			if c := root(n.X); c != nil && n.Op() == ir.ODOTPTR && len(n.Init()) == 0 {
				if v := c.element(n, c.values, c.last(pos)); v != nil {
					return v
				}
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

func (c *chain) element(sel *ir.SelectorExpr, values *ir.Name, index ir.Node) ir.Node {
	pos := sel.Pos()
	if c.data != nil && sel.Selection == c.data {
		return typecheck.Expr(ir.NewIndexExpr(pos, values, index))
	}
	if f := c.fields[sel.Selection]; f != nil {
		elem := typecheck.Expr(ir.NewIndexExpr(pos, values, index))
		return typecheck.Expr(ir.NewSelectorExpr(pos, ir.OXDOT, elem, f.Sym))
	}
	return nil
}

// traversal replaces a local cursor with a reverse index into a borrowed
// slice. Its header stays fixed even if the original owner grew earlier.
// The ordinary borrow and loop checks must prove the new body safe.
func (c *chain) traversal(loop *ir.ForStmt, init *ir.AssignStmt) ir.Node {
	p, ok := init.X.(*ir.Name)
	if !ok || !init.Def || p.Defn != init || p.Class != ir.PAUTO || p.Addrtaken() || p.IsClosureVar() || p.Curfn != c.head.Curfn {
		return nil
	}
	for _, n := range init.Init() {
		if decl, ok := n.(*ir.Decl); !ok || decl.X != p || len(n.Init()) != 0 {
			return nil
		}
	}
	cond, ok := loop.Cond.(*ir.BinaryExpr)
	if !ok || cond.Op() != ir.ONE || cond.X != p || !ir.IsNil(cond.Y) || len(cond.Init()) != 0 || len(cond.Y.Init()) != 0 {
		return nil
	}
	post, ok := loop.Post.(*ir.AssignStmt)
	if !ok || post.X != p || post.Def || len(post.Init()) != 0 {
		return nil
	}
	next, ok := post.Y.(*ir.SelectorExpr)
	if !ok || next.Op() != ir.ODOTPTR || next.X != p || next.Selection != c.link || len(next.Init()) != 0 {
		return nil
	}

	pos := loop.Pos()
	local := func(prefix string, value ir.Node) (*ir.Name, ir.Node) {
		fn := c.head.Curfn
		v := fn.NewLocal(pos, typecheck.LookupNum(prefix, len(fn.Dcl)), value.Type())
		as := ir.NewAssignStmt(pos, v, value)
		as.Def = true
		as.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, v))
		v.Defn = as
		return v, typecheck.Stmt(as)
	}
	view, bind := local(".ownershipChainView", c.values)
	length := typecheck.Expr(ir.NewUnaryExpr(pos, ir.OLEN, view))
	i, start := local(".ownershipCursor", typecheck.Expr(ir.NewBinaryExpr(pos, ir.OSUB, length, ir.NewInt(pos, 1))))
	test := typecheck.Expr(ir.NewBinaryExpr(pos, ir.OGE, i, ir.NewInt(pos, 0)))
	step := typecheck.Stmt(ir.NewAssignOpStmt(pos, ir.OSUB, i, ir.NewInt(pos, 1)))

	var project func(ir.Node) ir.Node
	project = func(n ir.Node) ir.Node {
		switch x := n.(type) {
		case *ir.SelectorExpr:
			if x.Op() == ir.ODOTPTR && x.X == p && len(x.Init()) == 0 {
				if elem := c.element(x, view, i); elem != nil {
					return elem
				}
			}
		case *ir.Name:
			if x == p || x == c.head {
				reject(n, "a chain cursor permits only payload field access")
			}
			return n
		case *ir.AddrExpr:
			if ir.Any(x.X, func(y ir.Node) bool { return y == p }) {
				reject(n, "a chain cursor cannot expose an address")
			}
		case *ir.ClosureExpr:
			for _, v := range x.Func.ClosureVars {
				if v.Canonical() == p {
					reject(n, "a chain cursor cannot be captured")
				}
			}
		}
		ir.EditChildrenWithHidden(n, project)
		return n
	}
	for k, stmt := range loop.Body {
		loop.Body[k] = project(stmt)
	}
	scan := ir.NewForStmt(pos, start, test, step, loop.Body, false)
	return typecheck.Stmt(ir.NewBlockStmt(pos, ir.Nodes{bind, scan}))
}
