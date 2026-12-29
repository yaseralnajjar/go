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
	inline       map[*ir.StructKeyExpr]ir.Node
	fields       map[*types.Field]*types.Field
}

func chainLayout(x *ir.Name) (*chain, *types.Type) {
	t := x.Type()
	if t == nil || !t.IsPtr() || t.IsShape() || t.Elem().IsShape() || !t.Elem().IsStruct() || t.Elem().NumFields() < 2 ||
		x.Class != ir.PAUTO || x.IsClosureVar() || x.AutoTemp() || x.Addrtaken() || x.Curfn != ir.CurFunc {
		return nil, nil
	}
	c := &chain{head: x}
	var fields []*types.Field
	for _, f := range t.Elem().Fields() {
		switch {
		case f.Sym == nil || f.Sym.IsBlank():
			return nil, nil
		case plain(f.Type), pointer(f.Type) && t.Elem().NumFields() == 2:
			if f.Type.HasShape() && !recordShape(f.Type) {
				return nil, nil
			}
			fields = append(fields, f)
		case c.link == nil && types.Identical(f.Type, t):
			c.link = f
		default:
			return nil, nil
		}
	}
	if c.link == nil {
		return nil, nil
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
		return nil, nil
	}
	return c, elem
}

func chainRoot(x *ir.Name) *chain {
	c, elem := chainLayout(x)
	if c == nil {
		return nil
	}
	storage := types.NewSlice(elem)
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
	if t := c.values.Type(); t.IsArray() {
		return ir.NewInt(pos, t.NumElem()-1)
	}
	return typecheck.Expr(ir.NewBinaryExpr(pos, ir.OSUB, c.length(pos), ir.NewInt(pos, 1)))
}

// literal returns a private, fully typed node. There must be no
// preallocated storage or hidden effects on the link itself.
func (c *chain) literal(v ir.Node) *ir.CompLitExpr {
	ptr, ok := v.(*ir.AddrExpr)
	if !ok || ptr.Op() != ir.OPTRLIT || ptr.Prealloc != nil || len(ptr.Init()) != 0 ||
		!types.Identical(ptr.Type(), c.head.Type()) {
		return nil
	}
	lit, ok := ptr.X.(*ir.CompLitExpr)
	if !ok || lit.Op() != ir.OSTRUCTLIT || lit.Prealloc != nil || len(lit.Init()) != 0 {
		return nil
	}
	return lit
}

// Return the push operand only when the literal transfers the entire old
// head. The link expression is just a name, with no intervening effects.
func (c *chain) push(rhs ir.Node, elem *types.Type) ir.Node {
	lit := c.literal(rhs)
	if lit == nil {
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
			if c.inline != nil {
				value = c.inline[kv]
				if value == nil {
					return nil
				}
			}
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
		return typecheck.Expr(ir.NewCompLitExpr(rhs.Pos(), ir.OCOMPLIT, elem, members))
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

// Prepare every payload before changing the original list. Calls and
// initialized allocations run in source order. Plain fields share a
// snapshot, as in a slice literal. Once all evaluations succeed the
// only operations left are truncation and pushes in tail-to-head order.
type chainInitializer struct {
	pointerBatch
	eval   ir.Nodes
	fields []*ir.StructKeyExpr
	pushes ir.Nodes
	extend bool
}

func (init *chainInitializer) field(fn *ir.Func, kv *ir.StructKeyExpr) {
	v := kv.Value
	if !kv.Field.Type.IsPtr() {
		if v.Op() != ir.OLITERAL || len(v.Init()) != 0 {
			kv.Value = init.snapshot(fn, v)
		}
		return
	}
	if saved := init.save(fn, v, &init.eval); saved != v {
		kv.Value = saved
		return
	}
	// A moved name still needs a binding at the evaluation point.
	// The regular owner checks also rule out a borrowed payload here.
	as := ir.NewAssignStmt(v.Pos(), nil, v)
	kv.Value = bindOwnerSlot(fn, as, kv.Field.Type)
	init.eval.Append(typecheck.Stmt(as))
}

func (c *chain) seed(init *chainInitializer, v ir.Node) bool {
	if v == c.head {
		init.extend = true
		return true
	}
	if ir.IsNil(v) && len(v.Init()) == 0 {
		return true
	}
	lit := c.literal(v)
	if lit == nil {
		return false
	}
	var linked bool
	for _, elem := range lit.List {
		kv, ok := elem.(*ir.StructKeyExpr)
		if !ok || len(kv.Init()) != 0 {
			return false
		}
		if kv.Field == c.link {
			if !c.seed(init, kv.Value) {
				return false
			}
			kv.Value = c.head
			linked = true
			continue
		}
		init.fields = append(init.fields, kv)
	}
	if !linked {
		lit.List.Append(ir.NewStructKeyExpr(v.Pos(), c.link, c.head))
	}
	init.pushes.Append(v)
	return true
}

func (c *chain) construct(as *ir.AssignStmt) ir.Nodes {
	var init chainInitializer
	if !c.seed(&init, as.Y) || as.Def && init.extend {
		reject(as, "chain literal must end at nil or the previous head")
		return nil
	}
	// A single push already has the right evaluation order. Leave its
	// operand intact for the direct append path.
	if init.extend && len(init.pushes) == 1 {
		return nil
	}
	for _, field := range init.fields {
		if v := c.inline[field]; v != nil {
			c.inline[field] = init.snapshot(c.head.Curfn, v)
		} else {
			init.field(c.head.Curfn, field)
		}
	}
	init.commit(&init.eval)
	if as.Def {
		as.Y = nil
		init.eval = append(ir.Nodes{as}, init.eval...)
	} else if !init.extend {
		as.Y = ir.NewNilExpr(as.Pos(), c.head.Type())
		init.eval.Append(as)
	}
	for _, v := range init.pushes {
		init.eval.Append(typecheck.Stmt(ir.NewAssignStmt(v.Pos(), c.head, v)))
	}
	return init.eval
}

// A recursive literal alone does not imply a list. A fixed tree can
// have a single recursive field and still move or replace whole subtrees.
// Leave those literals to the record checker. Only a nil test on the
// head or traversal cursor needs a variable-length representation.
func testedHeads(fn *ir.Func) map[*ir.Name]bool {
	tested := make(map[*ir.Name]bool)
	mark := func(x, y ir.Node) {
		if !ir.IsNil(y) {
			return
		}
		// A nil check can use a borrow of the head. Follow simple
		// declarations only. Substitution still requires a lifetime proof.
		p, _ := x.(*ir.Name)
		for p != nil && !tested[p] {
			tested[p] = true
			as, ok := p.Defn.(*ir.AssignStmt)
			if !ok || !as.Def || as.X != p || !recordDecl(as, p) {
				break
			}
			p, _ = as.Y.(*ir.Name)
		}
	}
	ir.Visit(fn, func(n ir.Node) {
		switch n := n.(type) {
		case *ir.BinaryExpr:
			if n.Op() == ir.OEQ || n.Op() == ir.ONE {
				mark(n.X, n.Y)
				mark(n.Y, n.X)
			}
		case *ir.ForStmt:
			if len(n.Init()) != 1 {
				return
			}
			init, ok := n.Init()[0].(*ir.AssignStmt)
			cond, test := n.Cond.(*ir.BinaryExpr)
			if ok && test && init.Def && cond.Op() == ir.ONE && cond.X == init.X {
				mark(init.Y, cond.Y)
			}
		}
	})
	return tested
}

func lowerChains(fn *ir.Func) {
	if fn.IsClosure() || fn.Wrapper() || fn.Dupok() && !fn.Type().HasShape() {
		return
	}
	var roots map[*ir.Name]*chain
	var tested map[*ir.Name]bool
	var outer lexicalScope
	outer.walk(fn.Body, func(s ir.Node, _ *lexicalScope) {
		a, ok := s.(*ir.AssignStmt)
		if !ok {
			return
		}
		x, ok := a.X.(*ir.Name)
		if !ok || a.Y != nil && (!a.Def || x.Defn != a || a.Y.Op() != ir.OPTRLIT && !ir.IsNil(a.Y)) {
			return
		}
		if a.Y != nil && a.Y.Op() == ir.OPTRLIT {
			if tested == nil {
				tested = testedHeads(fn)
			}
			if !tested[x] {
				return
			}
		}
		c := chainRoot(x)
		if c == nil {
			return
		}
		if roots == nil {
			roots = make(map[*ir.Name]*chain)
		}
		roots[x] = c
	})
	if len(roots) == 0 {
		return
	}
	foldChainAliases(fn, roots)
	inlineChainValues(fn, roots)
	root := func(n ir.Node) *chain { x, _ := n.(*ir.Name); return roots[x] }
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || as.Y == nil {
			return nil
		}
		c := root(as.X)
		if c == nil || !as.Def && (len(as.Init()) != 0 || as.Y.Op() != ir.OPTRLIT) {
			return nil
		}
		return c.construct(as)
	})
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
						if body := c.traversal(n, init, nil); body != nil {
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
				if len(c.inline) > 1 {
					// A promoted literal has private capacity. Reserve at most eight
					// words for its syntactic pushes. Loops can still grow the slice.
					size := int64(min(8, len(c.inline)))
					mk := ir.NewMakeExpr(pos, ir.OMAKESLICE, ir.NewInt(pos, 0), ir.NewInt(pos, size))
					mk.SetType(c.values.Type())
					mk.SetTypecheck(1)
					decl.Y = mk
				}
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
				if value := c.push(v, c.values.Type().Elem()); value != nil {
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
		case *ir.StarExpr:
			if field, ok := n.X.(*ir.SelectorExpr); ok {
				if c := root(field.X); c != nil && c.inline != nil && field.Selection == c.data {
					return c.element(field, c.last(pos))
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

// The post statement is the only permitted cursor update. The body
// can observe the current payload through short-lived local copies.
func (c *chain) cursor(loop *ir.ForStmt, init *ir.AssignStmt) *ir.Name {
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

	return p
}

// Replace a local cursor with a reverse index. Never copy the header of
// an owning pointer slice. The induction check verifies its stability
// throughout the loop, even if it grew before traversal.
func (c *chain) traversal(loop *ir.ForStmt, init *ir.AssignStmt, length *ir.Name) ir.Node {
	p := c.cursor(loop, init)
	if p == nil {
		return nil
	}
	pos := loop.Pos()
	fn := c.head.Curfn
	i := fn.NewLocal(pos, typecheck.LookupNum(".ownershipCursor", len(fn.Dcl)), types.Types[types.TINT])
	last := c.last(pos)
	if length != nil {
		last = typecheck.Expr(ir.NewBinaryExpr(pos, ir.OSUB, length, ir.NewInt(pos, 1)))
	}
	start := ir.NewAssignStmt(pos, i, last)
	start.Def = true
	start.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, i))
	i.Defn = start
	test := typecheck.Expr(ir.NewBinaryExpr(pos, ir.OGE, i, ir.NewInt(pos, 0)))
	if length != nil {
		// Keep the backing array bound visible to the ordinary index proof.
		upper := typecheck.Expr(ir.NewBinaryExpr(pos, ir.OLT, i, ir.NewInt(pos, c.values.Type().NumElem())))
		test = typecheck.Expr(ir.NewLogicalExpr(pos, ir.OANDAND, test, upper))
	}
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
