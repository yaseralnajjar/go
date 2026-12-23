// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// A cellOwner is one fresh allocation and all its stable pointer copies.
// When identity is unobservable, its contents can use the publication,
// guard and join proofs for a captured value. No worker receives an
// address into the parent's stack.
type cellOwner struct {
	root              *ir.Name
	init              ir.Node
	storage           *ir.Name
	written, invalid  bool
	captured, changed bool
}

type cellBinding struct {
	owner   *cellOwner
	indices cellIndices
	path    ir.Node // projection through an earlier binding, nil for the whole object
}

type cellBindings map[*ir.Name]cellBinding

// Only an unconditional declaration in main can establish a new root.
// A reborrow can be local to any block. Its declaration dominates its
// uses by Go scope rules, and inspect rejects reassignment or escape.
// Visit parents before children and resolve each name by identity.
func (bindings cellBindings) collect(fn *ir.Func, workers workerRoots, allowRoots bool) {
	var indices cellIndices
	checkIndex := func(at *ir.IndexExpr) (indexInterval, bool) {
		if indices == nil {
			indices = proveCellIndices(fn, workers, nil)
		}
		r, ok := indices[at]
		return r, ok
	}
	for _, stmt := range fn.Body {
		ir.Visit(stmt, func(n ir.Node) {
			as, ok := n.(*ir.AssignStmt)
			if !ok || !as.Def || as.Y == nil {
				return
			}
			x := recordLocal(fn, as)
			if x == nil || x.Defn != as || !recordDecl(as, x) || !pointer(x.Type()) ||
				as.Y.Type() != x.Type() || x.Type().HasShape() || !sharedField(x.Type().Elem()) {
				return
			}
			b := bindings.source(as.Y, checkIndex)
			b.indices = indices
			if b.owner == nil && allowRoots && n == stmt {
				b.owner = localCell(fn, x, as.Y)
			}
			if b.owner != nil {
				bindings[x] = b
			}
		})
	}
}

func (bindings cellBindings) source(rhs ir.Node, checkIndex func(*ir.IndexExpr) (indexInterval, bool)) cellBinding {
	if len(rhs.Init()) != 0 {
		return cellBinding{}
	}
	switch v := rhs.(type) {
	case *ir.Name:
		return bindings[v.Canonical()]
	case *ir.AddrExpr:
		if v.Op() != ir.OADDR || v.Prealloc != nil {
			break
		}
		// Reconstructing a projection must never re-evaluate an index,
		// perform a bounds check or expose another address.
		base := cellProjection(ir.OuterValue(v.X))
		if base == nil {
			break
		}
		b := bindings[base.Canonical()]
		if b.owner == nil {
			break
		}
		// The only closure variable allowed here is the exact base
		// of a known binding. check verifies every capture edge.
		path := projectionPath{local: base, checkIndex: checkIndex}
		if !sharedField(v.X.Type()) || path.resolve(v.X).root != base.Canonical() {
			break
		}
		if v.X.Op() != ir.ODEREF {
			// The address expression is removed at commit. Retain the
			// original nodes until we have saved their index proofs.
			b.path = v.X
		}
		return b
	}
	return cellBinding{}
}

func localCell(fn *ir.Func, x *ir.Name, rhs ir.Node) *cellOwner {
	b := &cellOwner{root: x}
	if n, ok := rhs.(*ir.UnaryExpr); ok && n.Op() == ir.ONEW && n.X.Op() == ir.OTYPE && len(n.Init()) == 0 {
		return b
	}
	if init := newInitializer(fn, rhs); init != nil {
		b.init = init.Y
	} else if lit := literalInitializer(rhs); lit != nil {
		b.init = lit
	} else {
		return nil
	}
	return b
}

func (bindings cellBindings) check(pkg *ir.Package, workers workerRoots) {
	for _, fn := range pkg.Funcs {
		for _, v := range fn.ClosureVars {
			x := v.Canonical()
			if b := bindings[x].owner; b != nil {
				b.captured = true
				if !workers.captures(fn, v) || v.Addrtaken() {
					b.invalid = true
				}
			}
		}
		bindings.inspect(fn)
	}
}

// Check every occurrence before editing. A write to a binding, an
// address observation or an untracked alias invalidates the whole owner.
// The initializer of a root can itself read another candidate.
func (bindings cellBindings) inspect(n ir.Node) bool {
	if cellProjection(n) != nil {
		return false
	}
	var base ir.Node
	switch v := n.(type) {
	case *ir.AssignStmt:
		if x, ok := v.X.(*ir.Name); ok && x.Defn == v {
			if b := bindings[x].owner; b != nil {
				if b.root == x && b.init != nil {
					bindings.inspect(b.init)
				}
				return false
			}
		}
	case *ir.Name:
		if b := bindings[v.Canonical()].owner; b != nil {
			b.invalid = true
		}
		return false
	case *ir.AddrExpr:
		base = v.X
	case *ir.SliceExpr:
		base = v.X
	}
	if base != nil {
		if x := cellProjection(ir.OuterValue(base)); x != nil {
			if b := bindings[x.Canonical()].owner; b != nil {
				b.invalid = true
			}
		}
	}
	// A read-only worker may take a value snapshot only if the whole
	// allocation is immutable through every alias, including in main.
	// Checked reborrow declarations above introduce no stores.
	storageTargets(n, func(dst ir.Node) {
		if x := cellProjection(ir.OuterValue(dst)); x != nil {
			if b := bindings[x.Canonical()].owner; b != nil {
				b.changed = true
			}
		}
	})
	return ir.DoChildrenWithHidden(n, bindings.inspect)
}

func normalizeSharedOwners(pkg *ir.Package, main *ir.Func, workers workerRoots, order []*ir.Func, indirect ir.NameSet, written map[*ir.Name]bool) {
	bindings := make(cellBindings)
	bindings.collect(main, workers, true)
	if len(bindings) == 0 {
		return
	}
	// Resolve aliases from parents to children. A worker can extend a
	// path, but it cannot introduce storage that outlives its frame.
	for _, fn := range order {
		bindings.collect(fn, workers, false)
	}
	for x := range indirect {
		if b := bindings[x].owner; b != nil {
			b.written = true
		}
	}
	bindings.check(pkg, workers)
	// Commit in declaration order so generated names are deterministic.
	for _, stmt := range main.Body {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok {
			continue
		}
		x, ok := as.X.(*ir.Name)
		if !ok || x.Defn != as {
			continue
		}
		b := bindings[x].owner
		if b == nil || b.root != x || b.invalid {
			continue
		}
		// Writes use the guarded publication protocol. Immutable
		// inputs use ordinary worker parameters, including forwarding
		// through a parent that never reads the value itself.
		if !b.written && (!b.captured || b.changed || !childValue(x.Type().Elem())) {
			continue
		}
		b.storage = main.NewLocal(as.Pos(), typecheck.LookupNum(".ownershipShared", len(main.Dcl)), x.Type().Elem())
		b.storage.Defn = as
		as.X, as.Y = b.storage, b.init
		as.Init()[0].(*ir.Decl).X = b.storage
		if b.written {
			written[b.storage] = true
		}
	}
	bindings.rewrite(main)
	for _, fn := range order {
		bindings.rewrite(fn)
	}
}

func (bindings cellBindings) replaced(x *ir.Name) bool {
	b := bindings[x.Canonical()].owner
	return b != nil && b.storage != nil
}

// Rebuild every path from the same capture. Each path step selects a
// strictly smaller subobject type. Simple pointer copies share the path.
func (bindings cellBindings) rewrite(fn *ir.Func) {
	fn.Dcl = slices.DeleteFunc(fn.Dcl, bindings.replaced)
	fn.ClosureVars = slices.DeleteFunc(fn.ClosureVars, bindings.replaced)
	captures := make(map[*cellOwner]*ir.Name)
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if i, ok := n.(*ir.Name); ok && i.Curfn != fn && !i.IsClosureVar() && i.Class == ir.PAUTO && typecheck.Target.OwnershipCellIndices[i].Origin != nil {
			return captureLocal(fn, i)
		}
		// All root declarations now initialize their backing storage.
		// Only the proved, side-effect-free alias declarations remain.
		if as, ok := n.(*ir.AssignStmt); ok {
			if x, ok := as.X.(*ir.Name); ok && x.Defn == as && bindings.replaced(x) {
				saves := bindings[x].saveIndices(fn, as)
				return typecheck.Stmt(ir.NewBlockStmt(as.Pos(), saves))
			}
		}
		x := cellProjection(n)
		if x == nil || !bindings.replaced(x) {
			ir.EditChildrenWithHidden(n, edit)
			return n
		}
		b := bindings[x.Canonical()]
		if b.path != nil {
			return projectCell(n, edit(ir.DeepCopy(n.Pos(), b.path)))
		}
		local := b.owner.storage
		if local.Class == ir.PEXTERN || fn == local.Curfn {
			return projectCell(n, local)
		}
		if captures[b.owner] == nil {
			captures[b.owner] = captureLocal(fn, local)
		}
		return projectCell(n, captures[b.owner])
	}
	ir.EditChildrenWithHidden(fn, edit)
}
