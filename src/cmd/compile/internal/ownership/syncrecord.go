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

// Synchronization requires a stable address, including through a capture.
// Project a record into individual cells only if every use selects a
// disjoint field. Keep ordinary subrecords intact so that a whole-value
// store and a read of one of its members still refer to the same storage.
type syncRecords struct {
	channels bool // include channel-bearing receivers when binding methods
	pkg      *ir.Package
	next     int
	captures map[[2]*ir.Name]*ir.Name
	contains map[*types.Type]bool
	roots    map[*ir.Name]*syncRecord
}

type syncRecord struct {
	def  *ir.AssignStmt // nil for a private zero-initialized global
	tree *localRecord
	init ir.Nodes
}

func syncLeaf(t *types.Type) bool {
	return mutexType(t) || onceType(t) || waitGroupType(t) || atomicType(t) || publicationType(t) || atomicValueType(t) || syncMapType(t)
}

// Stop at pointers. A field reached through a pointer belongs to a
// different allocation, which may also be reachable by another path.
func (p syncRecords) aggregate(t *types.Type) bool {
	if t == nil || !t.IsStruct() && !t.IsArray() || t.HasShape() || syncLeaf(t) {
		return false
	}
	if found, ok := p.contains[t]; ok {
		return found
	}
	has := func(t *types.Type) bool { return syncLeaf(t) || p.channels && t.IsChan() || p.aggregate(t) }
	var found bool
	if t.IsArray() {
		found = has(t.Elem())
	} else {
		for _, f := range t.Fields() {
			if has(f.Type) {
				found = true
				break
			}
		}
	}
	p.contains[t] = found
	return found
}

// recordStep accepts only pure projections and proven constant indices.
// A prefix is never a leaf. Observing that prefix directly exposes the
// original record and prevents splitting it, even in another function.
func (p syncRecords) path(n ir.Node) (*ir.Name, []recordKey) {
	if n.Op() != ir.ODOT && n.Op() != ir.ODOTPTR && n.Op() != ir.OINDEX || p.aggregate(n.Type()) {
		return nil, nil
	}
	var path []recordKey
	for {
		base, key := recordStep(n)
		if base == nil {
			return nil, nil
		}
		t := base.Type()
		if n.Op() == ir.ODOTPTR {
			// Only the root may be an indirection. Its declaration
			// proves that it points at fresh, non-nil storage.
			if _, ok := base.(*ir.Name); !ok {
				return nil, nil
			}
			t = t.Elem()
		}
		if !p.aggregate(t) || key.field != nil && !slices.Contains(t.Fields(), key.field) {
			return nil, nil
		}
		path = append(path, key)
		if x, ok := base.(*ir.Name); ok {
			return x, path
		}
		n = base
	}
}

// A pointer root must start with its own allocation. The use check
// below excludes copies, reassignments and observations of its address.
func (p *syncRecords) declaration(fn *ir.Func, n ir.Node) *ir.Name {
	as, ok := n.(*ir.AssignStmt)
	if !ok || as.Op() != ir.OAS {
		return nil
	}
	x, ok := as.X.(*ir.Name)
	if !ok || x.Class != ir.PAUTO || x.Curfn != fn || x.AutoTemp() || x.IsClosureVar() || !recordDecl(as, x) {
		return nil
	}
	t, v := x.Type(), as.Y
	if t.IsPtr() {
		if v == nil || v.Type() != t || len(v.Init()) != 0 {
			return nil
		}
		t = t.Elem()
		switch v.Op() {
		case ir.ONEW:
			if !recordDescriptor(fn, v.(*ir.UnaryExpr).X, t) {
				return nil
			}
			v = nil
		case ir.OPTRLIT:
			ptr := v.(*ir.AddrExpr)
			if ptr.Prealloc != nil {
				return nil
			}
			v = ptr.X
		default:
			return nil
		}
	}
	if !p.aggregate(t) {
		return nil
	}
	if v != nil {
		lit, ok := v.(*ir.CompLitExpr)
		if !ok || lit.Type() != t || lit.Op() != ir.OSTRUCTLIT || len(lit.Init()) != 0 {
			return nil
		}
		for _, e := range lit.List {
			f, ok := e.(*ir.StructKeyExpr)
			if !ok || len(e.Init()) != 0 || f.Field == nil || f.Field.Sym.IsBlank() || !slices.Contains(t.Fields(), f.Field) || p.aggregate(f.Field.Type) || syncLeaf(f.Field.Type) {
				return nil
			}
		}
	}
	return x
}

func lowerSyncRecords(pkg *ir.Package) {
	p := syncRecords{pkg: pkg, contains: make(map[*types.Type]bool), roots: make(map[*ir.Name]*syncRecord)}
	for _, x := range pkg.Externs {
		if x.Class == ir.PEXTERN && x.Sym().Pkg == types.LocalPkg && !types.IsExported(x.Sym().Name) &&
			x.Sym().Linkname == "" && x.Defn == nil && x.Embed == nil && p.aggregate(x.Type()) {
			p.roots[x] = &syncRecord{}
		}
	}
	for _, fn := range pkg.Funcs {
		if !concreteDeclaration(fn) {
			continue
		}
		for _, stmt := range fn.Body {
			if x := p.declaration(fn, stmt); x != nil {
				p.roots[x] = &syncRecord{def: stmt.(*ir.AssignStmt)}
			}
		}
	}
	if len(p.roots) == 0 {
		return
	}
	for _, fn := range pkg.Funcs {
		ir.DoChildrenWithHidden(fn, p.check)
	}
	if len(p.roots) == 0 {
		return
	}

	// Materialize all explicit fields in source order, including those
	// never read. Their initializers may have side effects. Other fields
	// acquire zero slots on first reference, at the same declaration.
	for _, fn := range pkg.Funcs {
		ir.WithFunc(fn, func() {
			for _, stmt := range fn.Body {
				if x, r := p.definition(stmt); r != nil {
					for key, v := range recordElements(fn, r.def.Y) {
						p.slot(x, []recordKey{key}, key.field.Type, v)
					}
				}
			}
		})
	}
	first := len(pkg.Externs)
	p.captures = make(map[[2]*ir.Name]*ir.Name)
	for _, fn := range pkg.Funcs {
		ir.WithFunc(fn, func() { ir.EditChildrenWithHidden(fn, p.edit) })
	}
	lowerRecordSnapshots(pkg, pkg.Externs[first:])
	remove := func(x *ir.Name) bool {
		r := p.roots[x.Canonical()]
		return r != nil && r.tree != nil
	}
	pkg.Externs = slices.DeleteFunc(pkg.Externs, remove)
	for _, fn := range pkg.Funcs {
		fn.Dcl = slices.DeleteFunc(fn.Dcl, remove)
		fn.ClosureVars = slices.DeleteFunc(fn.ClosureVars, remove)
		rewriteStatements(fn, func(n ir.Node) ir.Nodes {
			if _, r := p.definition(n); r != nil {
				return r.init
			}
			return nil
		})
	}
}

func (p *syncRecords) definition(n ir.Node) (*ir.Name, *syncRecord) {
	if as, ok := n.(*ir.AssignStmt); ok {
		if x, ok := as.X.(*ir.Name); ok {
			if r := p.roots[x]; r != nil && r.def == as {
				return x, r
			}
		}
	}
	return nil, nil
}

// Inspect all references before replacing any. A whole-record store
// or a use in a different closure can expose the enclosing record.
func (p *syncRecords) check(n ir.Node) bool {
	if _, r := p.definition(n); r != nil {
		if r.def.Y != nil {
			p.check(r.def.Y)
		}
		return false
	}
	switch v := n.(type) {
	case *ir.Name:
		delete(p.roots, v.Canonical())
		return false
	case *ir.AddrExpr:
		if v.Op() == ir.OADDR && !syncLeaf(v.X.Type()) {
			base := ir.OuterValue(v.X)
			if sel, ok := base.(*ir.SelectorExpr); ok && sel.Op() == ir.ODOTPTR {
				base = sel.X
			}
			if x, ok := base.(*ir.Name); ok {
				delete(p.roots, x.Canonical())
			}
		}
	}
	if x, _ := p.path(n); x != nil && p.roots[x.Canonical()] != nil {
		return false
	}
	return ir.DoChildrenWithHidden(n, p.check)
}

func (p *syncRecords) edit(n ir.Node) ir.Node {
	if _, r := p.definition(n); r != nil {
		for _, def := range r.init {
			ir.EditChildrenWithHidden(def, p.edit)
		}
		return n
	}
	if x, path := p.path(n); x != nil && p.roots[x.Canonical()] != nil {
		return p.capture(x, p.slot(x.Canonical(), path, n.Type(), nil))
	}
	ir.EditChildrenWithHidden(n, p.edit)
	return n
}

// Recreate the lexical chain so the same captured field still has
// exactly one identity across nested workers and callbacks.
func (p *syncRecords) capture(x, slot *ir.Name) *ir.Name {
	if !x.IsClosureVar() {
		return slot
	}
	key := [2]*ir.Name{x, slot}
	if v := p.captures[key]; v != nil {
		return v
	}
	v := ir.NewClosureVar(x.Pos(), x.Curfn, p.capture(x.Outer, slot))
	v.SetAddrtaken(slot.Addrtaken())
	p.captures[key] = v
	return v
}

func (p *syncRecords) slot(root *ir.Name, path []recordKey, t *types.Type, value ir.Node) *ir.Name {
	r := p.roots[root]
	if r.tree == nil {
		r.tree = newRecord(nil, nil)
	}
	tree := r.tree
	for i := len(path) - 1; i > 0; i-- {
		k := path[i]
		if tree.children[k] == nil {
			tree.children[k] = newRecord(tree, nil)
		}
		tree = tree.children[k]
	}
	if slot := tree.fields[path[0]]; slot != nil {
		return slot
	}
	sym := typecheck.LookupNum(".syncField", p.next)
	p.next++
	var slot *ir.Name
	if r.def == nil {
		slot = ir.NewNameAt(root.Pos(), sym, t)
		slot.Class = ir.PEXTERN
		p.pkg.Externs = append(p.pkg.Externs, slot)
	} else {
		slot = root.Curfn.NewLocal(root.Pos(), sym, t)
		z := ir.NewAssignStmt(root.Pos(), slot, value)
		if value != nil {
			z.Def = true
			slot.Defn = z
		}
		z.PtrInit().Append(ir.NewDecl(root.Pos(), ir.ODCL, slot))
		r.init.Append(typecheck.Stmt(z))
	}
	slot.SetAddrtaken(syncLeaf(t))
	tree.fields[path[0]] = slot
	return slot
}
