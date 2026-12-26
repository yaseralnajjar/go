// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// The identity of a channel belongs to an execution of make, not to
// the variable holding the handle. Give each creation in the entry
// sequence a distinct binding. Retain all stores until every use has
// the same reaching creation on every path, including backedges.
type channelBindings struct {
	fn       *ir.Func
	locals   ir.NameSet
	copies   map[ir.Node]bool
	roots    map[ir.Node]*ir.Name
	points   map[ir.Node]*flowPoint
	reads    []channelRead
	captures ir.NameSet
}

type channelRead struct {
	at         ir.Node
	name, root *ir.Name
	proof      *valueProof
}

func channelLocal(fn *ir.Func, n ir.Node) *ir.Name {
	x, ok := n.(*ir.Name)
	if ok && x.Class == ir.PAUTO && assignmentName(fn, x) && !x.Addrtaken() && x.Type() != nil && x.Type().IsChan() {
		return x
	}
	return nil
}

func resolveChannelBindings(pkg *ir.Package) {
	for _, fn := range pkg.Funcs {
		if !concreteBody(fn) || !slices.ContainsFunc(fn.Dcl, func(x *ir.Name) bool { return channelLocal(fn, x) != nil }) {
			continue
		}
		b := channelBindings{
			fn: fn, copies: make(map[ir.Node]bool),
			roots: make(map[ir.Node]*ir.Name), points: make(map[ir.Node]*flowPoint),
		}
		if !b.collect() {
			continue
		}
		if len(b.locals) != 0 {
			if !b.prove() {
				continue
			}
			ir.WithFunc(fn, func() { b.apply(pkg) })
		}
		b.compare()
	}
}

// A repeated allocation cannot be represented by one entry handle.
// Copies may execute in loops because they have no observable effects.
func (b *channelBindings) collect() bool {
	for _, stmt := range b.fn.Body {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || as.Op() != ir.OAS || as.Y == nil || as.Y.Op() != ir.OMAKECHAN {
			continue
		}
		x := channelLocal(b.fn, as.X)
		if x == nil || !types.Identical(x.Type(), as.Y.Type()) {
			continue
		}
		if as.Def && x.Defn == as && recordDecl(as, x) {
			b.roots[as] = x
		} else if !as.Def && len(as.Init()) == 0 {
			y := ir.NewNameAt(as.Pos(), typecheck.LookupNum(".channel", len(b.roots)), x.Type())
			y.Class, y.Curfn, y.Defn = ir.PAUTO, b.fn, as
			b.roots[as] = y
			b.locals.Add(x)
		}
	}
	var scan func(ir.Node) bool
	scan = func(n ir.Node) bool {
		switch v := n.(type) {
		case *ir.AssignStmt:
			x := channelLocal(b.fn, v.X)
			if x != nil && b.roots[v] == nil {
				if v.Op() != ir.OAS || !recordDecl(v, x) && (v.Def || len(v.Init()) != 0) ||
					v.Y != nil && !b.copy(x, v.Y) {
					return true
				}
				b.copies[v] = true
				b.locals.Add(x)
				return false
			}
		case *ir.AssignListStmt:
			if slices.ContainsFunc(v.Lhs, func(x ir.Node) bool { return channelLocal(b.fn, x) != nil }) {
				if _, ok := assignmentDecls(b.fn, v); !ok {
					return true
				}
				for i, lhs := range v.Lhs {
					x := channelLocal(b.fn, lhs)
					if x == nil || !b.copy(x, v.Rhs[i]) {
						return true
					}
					b.locals.Add(x)
				}
				b.copies[v] = true
				return false
			}
		case *ir.RangeStmt:
			if channelLocal(b.fn, v.Key) != nil || channelLocal(b.fn, v.Value) != nil {
				return true
			}
		}
		return ir.DoChildrenWithHidden(n, scan)
	}
	return !scan(b.fn)
}

func (b *channelBindings) copy(x *ir.Name, n ir.Node) bool {
	y, ok := n.(*ir.Name)
	return ok && len(n.Init()) == 0 && types.Identical(x.Type(), y.Type()) &&
		(channelLocal(b.fn, y) != nil || y.Curfn == b.fn && y.Class == ir.PPARAM && !ir.Reassigned(y))
}

func (b *channelBindings) prove() bool {
	read := func(n ir.Node, x *ir.Name) {
		b.points[n] = nil
		b.reads = append(b.reads, channelRead{at: n, name: x})
	}
	var visit func(ir.Node) bool
	visit = func(n ir.Node) bool {
		if b.copies[n] {
			return false
		}
		if as, ok := n.(*ir.AssignStmt); ok && b.roots[n] != nil {
			return visit(as.Y)
		}
		if lit, ok := n.(*ir.ClosureExpr); ok {
			for _, v := range lit.Func.ClosureVars {
				x := v.Canonical()
				if b.locals.Has(x) {
					if ir.Reassigned(x) {
						return true
					}
					b.captures.Add(x)
					read(n, x)
				}
			}
		}
		return ir.DoChildrenWithHidden(n, func(child ir.Node) bool {
			if x, ok := child.(*ir.Name); ok && b.locals.Has(x) {
				read(n, x)
				return false
			}
			return visit(child)
		})
	}
	if visit(b.fn) {
		return false
	}
	values := valueFlow{}
	r := values.graph(b.fn, b.points)
	if r == nil {
		return false
	}
	// The only captured aliases we can substitute are single-definition
	// locals that neither the declaring frame nor a closure can rebind.
	for x := range b.captures {
		delete(r.blocked, x)
	}
	r.positions = r.flow.writePositions(r.entry, func(x *ir.Name) bool { return channelLocal(b.fn, x) != nil })
	r.parent = r.flow.predecessorTree(r.entry)
	origin := func(n ir.Node, x *ir.Name) *ir.Name {
		if root := b.roots[n]; root != nil {
			return root
		}
		return functionOrigin(n, x)
	}
	for i := range b.reads {
		use := &b.reads[i]
		p := b.points[use.at]
		if p == nil || r.parent[p] == nil {
			return false
		}
		use.root = r.candidate(p, use.name, origin)
		if use.root == nil || !types.Identical(use.name.Type(), use.root.Type()) {
			return false
		}
		use.proof = r.require(r.need(p, use.name, valueGoal{target: use.root}))
	}
	r.solve()
	for _, use := range b.reads {
		if use.proof.failed {
			return false
		}
	}
	return true
}

func (b *channelBindings) apply(pkg *ir.Package) {
	aliases := make(map[*ir.Name]*ir.Name)
	// Substitute all operands together. One operand may retain a
	// previous generation of a name that another operand now reads.
	bySite := make(map[ir.Node]map[ir.Node]*ir.Name)
	for _, use := range b.reads {
		if b.captures.Has(use.name) {
			aliases[use.name] = use.root
		}
		if bySite[use.at] == nil {
			bySite[use.at] = make(map[ir.Node]*ir.Name)
		}
		bySite[use.at][use.name] = use.root
	}
	for n, slots := range bySite {
		ir.EditChildrenWithHidden(n, func(child ir.Node) ir.Node {
			if x := slots[child]; x != nil {
				return x
			}
			return child
		})
	}
	if len(aliases) != 0 {
		for _, fn := range pkg.Funcs {
			for _, v := range fn.ClosureVars {
				if root := aliases[v.Canonical()]; root != nil {
					if v.Outer == v.Canonical() {
						v.Outer = root
					}
					v.Defn = root
				}
			}
		}
	}
	keep := make(ir.NameSet)
	for _, stmt := range b.fn.Body {
		if x := b.roots[stmt]; x != nil {
			as := stmt.(*ir.AssignStmt)
			if as.X != x {
				b.fn.Dcl = append(b.fn.Dcl, x)
				as.X, as.Def = x, true
				as.PtrInit().Append(typecheck.Stmt(ir.NewDecl(as.Pos(), ir.ODCL, x)))
			}
			keep.Add(x)
		}
	}
	eraseBindingStores(b.fn, b.copies)
	b.fn.Dcl = slices.DeleteFunc(b.fn.Dcl, func(x *ir.Name) bool { return b.locals.Has(x) && !keep.Has(x) })
}

// Once every use denotes its reaching creation, two local handles
// compare equal exactly when they name the same make. Keep the makes
// themselves, including any evaluation of their capacity. A parameter
// may alias another parameter, so its identity is not a local proof.
func (b *channelBindings) compare() {
	if len(b.roots) == 0 {
		return
	}
	writes := indexOracle(b.fn)
	root := func(n ir.Node) (*ir.Name, bool) {
		if n.Op() == ir.ONIL && len(n.Init()) == 0 {
			return nil, true
		}
		x := channelLocal(b.fn, n)
		return x, x != nil && b.roots[x.Defn] == x && !writes().Reassigned(x)
	}
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if e, ok := n.(*ir.BinaryExpr); ok && (e.Op() == ir.OEQ || e.Op() == ir.ONE) && len(e.Init()) == 0 {
			x, xok := root(e.X)
			y, yok := root(e.Y)
			if xok && yok && (x != nil || y != nil) {
				equal := x == y
				if e.Op() == ir.ONE {
					equal = !equal
				}
				return ir.NewBasicLit(e.Pos(), e.Type(), constant.MakeBool(equal))
			}
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	ir.EditChildrenWithHidden(b.fn, edit)
}
