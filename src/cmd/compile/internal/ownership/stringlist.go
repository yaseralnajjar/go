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

// A receiver holds the roots of its immutable fields.
// Every list has one origin. Growth only adds loans. A copy or subslice can expose
// any element up to its capacity, so keep the entire backing set live.
// Follow the definition edges, independently of declaration order, and
// share the result between views of the same immutable array.
// When planning last uses, track the array itself separately from
// the snapshots it borrows. The list verifier rediscovers those arrays.
func backingRoots(fn *ir.Func, roots, arrays map[*ir.Name]*ir.Name) map[*ir.Name][]*ir.Name {
	if len(roots) == 0 && arrays == nil {
		return nil
	}
	// A private list can append in branches and loops. Every borrowed
	// snapshot must already be live at the declaration. Hold the union
	// of those roots through the last use, even on paths that skip an append.
	var appended map[*ir.Name][]*ir.Name
	ir.VisitList(fn.Body, func(n ir.Node) {
		as, ok := n.(*ir.AssignStmt)
		if !ok {
			return
		}
		x, ok := as.X.(*ir.Name)
		if !ok || !stringList(x.Type()) || !selfAppend(as, x) {
			return
		}
		for _, arg := range as.Y.(*ir.CallExpr).Args[1:] {
			name, _ := arg.(*ir.Name)
			if root := roots[name]; root != nil {
				if appended == nil {
					appended = make(map[*ir.Name][]*ir.Name)
				}
				appended[x] = append(appended[x], root)
			}
		}
	})
	var lists map[*ir.Name][]*ir.Name
	var path []*ir.Name
	for _, x := range fn.Dcl {
		if lit := borrowedLiteral(x); lit != nil {
			for _, elt := range lit.List {
				k, ok := elt.(*ir.StructKeyExpr)
				if !ok || !k.Field.Type.IsString() {
					continue
				}
				name := stringSource(k.Value)
				if root := roots[name]; root != nil {
					if lists == nil {
						lists = make(map[*ir.Name][]*ir.Name)
					}
					lists[x] = append(lists[x], root)
				}
			}
			continue
		}
		if !stringList(x.Type()) || x.Class != ir.PAUTO {
			continue
		}
		if lists == nil {
			lists = make(map[*ir.Name][]*ir.Name)
		}
		path = path[:0]
		var set []*ir.Name
		var array *ir.Name
		for x != nil && x.Class == ir.PAUTO && x.Curfn == fn {
			if known, ok := lists[x]; ok {
				set, array = known, arrays[x]
				break
			}
			path = append(path, x)
			lists[x] = nil
			set = appended[x]
			as, ok := x.Defn.(*ir.AssignStmt)
			if !ok || !as.Def || as.X != x {
				break
			}
			if as.Y != nil && as.Y.Op() == ir.OMAKESLICE {
				array = x
				break
			}
			if call := listCall(as.Y); call != nil && len(call.Args) > 0 {
				array = x
				name, _ := call.Args[0].(*ir.Name)
				if root := roots[name]; root != nil {
					set = append(set, root)
				}
				break
			}
			if lit, ok := as.Y.(*ir.CompLitExpr); ok && lit.Op() == ir.OSLICELIT {
				for _, item := range lit.List {
					name, _ := item.(*ir.Name)
					if root := roots[name]; root != nil {
						set = append(set, root)
					}
				}
				break
			}
			x = listSource(as.Y)
		}
		for _, name := range path {
			lists[name] = set
			if arrays != nil && array != nil {
				arrays[name] = array
			}
		}
	}
	return lists
}

func listSource(v ir.Node) *ir.Name {
	if s, ok := v.(*ir.SliceExpr); ok && (s.Op() == ir.OSLICE || s.Op() == ir.OSLICE3) && len(s.Init()) == 0 {
		v = s.X
	}
	if x, ok := v.(*ir.Name); ok && stringList(x.Type()) && !x.IsClosureVar() {
		return x
	}
	return nil
}

func listBinding(as *ir.AssignStmt, v ir.Node) bool {
	x, ok := as.X.(*ir.Name)
	return ok && as.Y == v && as.Def && x.Defn == as && x.Class == ir.PAUTO && stringList(x.Type())
}

// Check every reference, including hidden operands. In particular, no
// element address, mutable destination or captured header can escape.
func (c *checker) checkStringLists() {
	fn := c.fn
	var reads presenceReads
	c.tableLoans = collectTableLoans(fn)
	w := nodeWalk{parent: fn}
	w.visit = func(n ir.Node) bool {
		parent, grand, outer := w.parent, w.grand, w.outer
		if d, ok := n.(*ir.StarExpr); ok && d.Op() == ir.ODEREF {
			if p := zeroSlot(d.X); c.nullable.Has(p) {
				reads = append(reads, presenceRead{d, p})
			}
		}
		if x, ok := n.(*ir.Name); ok && x.Op() == ir.ONAME && !ir.IsBlank(x) {
			if x.Op() == ir.ONAME && reads.checkRowUse(fn, x, &w) {
				return false
			}
			if x.Op() == ir.ONAME && borrowedTable(x) {
				if !scalarTableUse(fn, x, parent, grand, outer, false) {
					reject(x, "package array requires a read-only access")
				}
				return false
			}
			if c.tableLoans.check(x) {
				if !c.tableLoans.use(fn, x, parent, grand, false) {
					reject(x, "package string table requires a read-only access")
				}
				return false
			}
			if !stringList(x.Type()) {
				return false
			}
			if c.listRoots == nil {
				c.listRoots = make(map[*ir.Name]*ir.Name)
			}
			if x.Curfn != fn || x.IsClosureVar() || x.Addrtaken() || !listUse(x, parent, grand, c.growing) {
				reject(x, "string list requires a read-only local or parameter")
			}
			return false
		}
		return w.children(n)
	}
	for _, stmt := range fn.Body {
		w.visit(stmt)
	}
	reads.verify(fn, c)
}

// A direct comparison, byte copy or concatenation finishes while
// the list is live. Give a stored or returned element independent
// storage. The normal snapshot inference then handles every later use.
func copyListElements(fn *ir.Func) {
	if !slices.ContainsFunc(fn.Dcl, func(x *ir.Name) bool { return stringList(x.Type()) }) {
		return
	}
	loans := collectTableLoans(fn)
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
		if ok && idx.Op() == ir.OINDEX && stringList(idx.X.Type()) && !loans.table(idx.X) && len(idx.Init()) == 0 {
			*v = copyString(idx)
		}
	})
}

func listUse(x *ir.Name, parent, grand ir.Node, growing map[*ir.Name]*ir.Name) bool {
	_, private := growing[x]
	switch n := parent.(type) {
	case *ir.ReturnStmt:
		return returnsList(x.Curfn) && len(n.Results) == 1 && n.Results[0] == x
	case *ir.Decl:
		return n.X == x
	case *ir.AssignStmt:
		return n.X == x && (listDefinition(n, x) || selfAppend(n, x)) || !private && listBinding(n, x)
	case *ir.SliceExpr:
		if listSource(n) != x {
			return false
		}
		switch use := grand.(type) {
		case *ir.ReturnStmt:
			return returnsList(x.Curfn) && len(use.Results) == 1 && use.Results[0] == n && listPrefix(n) == x
		case *ir.AssignStmt:
			return !private && listBinding(use, n)
		case *ir.CallExpr:
			return directTarget(use) != nil && !use.GoDefer && slices.Contains(use.Args, ir.Node(n))
		}
	case *ir.BinaryExpr:
		return (n.Op() == ir.OEQ || n.Op() == ir.ONE) && (ir.IsNil(n.X) || ir.IsNil(n.Y))
	case *ir.IndexExpr:
		if n.Op() != ir.OINDEX || n.X != x || grand == nil {
			return false
		}
		if as, ok := grand.(*ir.AssignStmt); ok && as.X == n {
			return listStore(as, listInput(x.Curfn))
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
		if as, ok := grand.(*ir.AssignStmt); ok && as.Y == n && selfAppend(as, x) {
			return private && !n.IsDDD
		}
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
	if listSource(n.Y) != nil {
		c.setExtent(x, c.listView(n.Y))
	} else if n.Y != nil && !ir.IsNil(n.Y) {
		c.listLiteral(n.Y)
	}
	if lit, ok := n.Y.(*ir.CompLitExpr); ok {
		c.setExtent(x, extent{lit.Len, lit.Len})
	}
	c.declare(x)
}

func (c *checker) listView(v ir.Node) extent {
	x := listSource(v)
	if x == nil {
		reject(v, "string list view requires a named list")
		return extent{}
	}
	if !textTable(x) {
		c.owner(x)
	}
	if s, ok := v.(*ir.SliceExpr); ok {
		for _, endpoint := range []ir.Node{s.Low, s.High, s.Max} {
			if endpoint != nil {
				c.value(endpoint)
			}
		}
		e := c.viewExtent(s)
		if !s.Bounded() {
			reject(s, "string list view requires proven bounds")
		}
		return e
	}
	return c.extents[x]
}

func (c *checker) listArgument(n *ir.CallExpr, fn *ir.Func, i int, deferred bool) {
	a := n.Args[i]
	if deferred || n.GoDefer || directTarget(n) != fn || len(a.Init()) != 0 ||
		!c.functions[fn] && !readsParam(typecheck.Target.OwnershipSummaries[fn].ReadOnly, i) {
		reject(a, "string list requires an immediate checked read-only call")
		return
	}
	if c.tableLoans.view(a) {
		// The late table audit checks the final read-only summary.
		n.NoInline = true
	}
	switch a.Op() {
	case ir.ONIL:
	case ir.ONAME, ir.OSLICE, ir.OSLICE3:
		c.listView(a)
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
