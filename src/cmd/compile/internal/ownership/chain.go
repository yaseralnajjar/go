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

// If every link points to the previous head and no node address escapes,
// a private chain is a sequence of payloads. Store the oldest value first.
// Each slot holds a pointer-free value or owns one independent allocation.
// The usual slice checks govern borrowing, moves and iterative cleanup.
type chain struct {
	head, values *ir.Name
	link, data   *types.Field
	fields       map[*types.Field]*types.Field
}

func chainRoot(x *ir.Name) *chain {
	t := x.Type()
	if t == nil || !t.IsPtr() || t.IsShape() || t.Elem().IsShape() || !t.Elem().IsStruct() || t.Elem().NumFields() < 2 ||
		x.Class != ir.PAUTO || x.IsClosureVar() || x.AutoTemp() || x.Addrtaken() || x.Curfn != ir.CurFunc {
		return nil
	}
	c := &chain{head: x}
	var fields []*types.Field
	for _, f := range t.Elem().Fields() {
		switch {
		case f.Sym == nil || f.Sym.IsBlank():
			return nil
		case plain(f.Type), pointer(f.Type) && t.Elem().NumFields() == 2:
			if f.Type.HasShape() && !recordShape(f.Type) {
				return nil
			}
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
	}
	storage := types.NewSlice(elem)
	if !appendElement(elem) && !pointerSlice(storage) {
		return nil
	}
	sym := typecheck.LookupNum(".ownershipChain", len(x.Curfn.Dcl))
	c.values = x.Curfn.NewLocal(x.Pos(), sym, storage)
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

// A saved head followed immediately by h = h.next (or h = old.next)
// gives the payload its own lifetime. The old link still points into h,
// so it must never be read or written through the detached node. Lower
// the pair to a load and a cut in the same scope. For owned pointers the
// ordinary take check must prove an exclusive, nonempty last slot.
type detachedNode struct {
	chain *chain
	value *ir.Name
}

func detachHeads(fn *ir.Func, roots map[*ir.Name]*chain) map[*ir.Name]detachedNode {
	var detached map[*ir.Name]detachedNode
	scan := func(body *ir.Nodes) {
		for i, n := range *body {
			save, ok := n.(*ir.AssignStmt)
			if !ok || !save.Def || i+1 == len(*body) {
				continue
			}
			head, _ := save.Y.(*ir.Name)
			c := roots[head]
			if c == nil {
				continue
			}
			old := recordLocal(fn, save)
			if old == nil || old.Defn != save || !recordDecl(save, old) {
				continue
			}
			step, ok := (*body)[i+1].(*ir.AssignStmt)
			if !ok || step.Def || step.X != head || len(step.Init()) != 0 {
				continue
			}
			next, ok := step.Y.(*ir.SelectorExpr)
			if !ok || next.Op() != ir.ODOTPTR || next.Selection != c.link || len(next.Init()) != 0 ||
				next.X != head && next.X != old {
				continue
			}
			pos := save.Pos()
			value := fn.NewLocal(pos, typecheck.LookupNum(".ownershipPayload", len(fn.Dcl)), c.values.Type().Elem())
			load := ir.NewAssignStmt(pos, value, ir.NewIndexExpr(pos, c.values, c.last(pos)))
			load.Def = true
			load.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, value))
			value.Defn = load
			(*body)[i] = typecheck.Stmt(load)
			next.X = head
			if detached == nil {
				detached = make(map[*ir.Name]detachedNode)
			}
			detached[old] = detachedNode{c, value}
		}
	}
	ir.Visit(fn, func(n ir.Node) { statementLists(n, scan) })
	return detached
}

func lowerChains(fn *ir.Func) {
	if fn.IsClosure() || fn.Wrapper() || fn.Dupok() && !fn.Type().HasShape() {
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
	detached := detachHeads(fn, roots)
	private := func(n ir.Node) bool {
		x, _ := n.(*ir.Name)
		return roots[x] != nil || detached[x].value != nil
	}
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
				if private(v.Canonical()) {
					reject(n, "a chain head cannot be captured")
				}
			}
		case *ir.Name:
			if private(n) {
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
			if n.Op() != ir.ODOTPTR || len(n.Init()) != 0 {
				break
			}
			x, _ := n.X.(*ir.Name)
			if d := detached[x]; d.value != nil {
				if v := d.chain.project(n, d.value); v != nil {
					return v
				}
			} else if c := roots[x]; c != nil {
				if v := c.element(n, c.last(pos)); v != nil {
					return v
				}
			}
		case *ir.AddrExpr:
			if ir.Any(n.X, private) {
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

func (c *chain) element(sel *ir.SelectorExpr, index ir.Node) ir.Node {
	elem := typecheck.Expr(ir.NewIndexExpr(sel.Pos(), c.values, index))
	return c.project(sel, elem)
}

func (c *chain) project(sel *ir.SelectorExpr, elem ir.Node) ir.Node {
	if c.data != nil && sel.Selection == c.data {
		return elem
	}
	if f := c.fields[sel.Selection]; f != nil {
		return typecheck.Expr(ir.NewSelectorExpr(sel.Pos(), ir.OXDOT, elem, f.Sym))
	}
	return nil
}

// Replace a local cursor with a reverse index. Never copy the header of
// an owning pointer slice. The induction check verifies its stability
// throughout the loop, even if it grew before traversal.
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
	fn := c.head.Curfn
	i := fn.NewLocal(pos, typecheck.LookupNum(".ownershipCursor", len(fn.Dcl)), types.Types[types.TINT])
	start := ir.NewAssignStmt(pos, i, c.last(pos))
	start.Def = true
	start.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, i))
	i.Defn = start
	test := typecheck.Expr(ir.NewBinaryExpr(pos, ir.OGE, i, ir.NewInt(pos, 0)))
	step := typecheck.Stmt(ir.NewAssignOpStmt(pos, ir.OSUB, i, ir.NewInt(pos, 1)))

	var project func(ir.Node) ir.Node
	project = func(n ir.Node) ir.Node {
		switch x := n.(type) {
		case *ir.SelectorExpr:
			if x.Op() == ir.ODOTPTR && x.X == p && len(x.Init()) == 0 {
				if elem := c.element(x, i); elem != nil {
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
	return typecheck.Stmt(ir.NewForStmt(pos, typecheck.Stmt(start), test, step, loop.Body, false))
}
