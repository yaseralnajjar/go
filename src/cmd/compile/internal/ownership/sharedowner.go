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

// A cellOwner is one fresh allocation and all its stable aliases.
// When identity is unobservable, its contents can use the publication,
// guard and join proofs for a captured value. No worker receives an
// address into the parent's stack.
type cellOwner struct {
	root              *ir.Name
	init              ir.Node
	storage           *ir.Name
	dimensions        extent // original slice header, zero for a pointer
	elements          int64  // largest end visible to a subscript
	checkLength       bool   // an index still needs the original bounds check
	written, invalid  bool
	captured, changed bool
}

type cellBinding struct {
	owner     *cellOwner
	window    *cellWindow // nil for the original header
	indices   cellIndices
	endpoints []*cellEndpoint
	path      ir.Node // projection through an earlier binding, nil for the whole object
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
			indices = proveCellIndices(fn, workers, bindings.selection)
		}
		r, ok := indices[at]
		return r, ok
	}
	// Discover all stable headers before asking for index proofs. A
	// pointer declaration may precede an unrelated slice declaration
	// whose subscript belongs in the same function-wide proof.
	type declaration struct {
		stmt *ir.AssignStmt
		root bool
	}
	var pointers []declaration
	endpoints := proveCellEndpoints(fn, workers)
	bind := func(as *ir.AssignStmt, root bool) {
		x := as.X.(*ir.Name)
		var b cellBinding
		if x.Type().IsSlice() {
			b = bindings.slice(as.Y, endpoints)
		} else {
			b = bindings.source(as.Y, checkIndex)
		}
		b.indices = indices
		if b.owner == nil && root {
			b.owner = localCell(fn, x, as.Y)
		}
		if b.owner != nil {
			bindings[x] = b
		}
	}
	for _, stmt := range fn.Body {
		ir.Visit(stmt, func(n ir.Node) {
			as, ok := n.(*ir.AssignStmt)
			if !ok || !as.Def || as.Y == nil {
				return
			}
			x := recordLocal(fn, as)
			if x == nil || x.Defn != as || !recordDecl(as, x) ||
				(!pointer(x.Type()) && !view(x.Type())) || as.Y.Type() != x.Type() ||
				x.Type().HasShape() || !sharedField(x.Type().Elem()) {
				return
			}
			if x.Type().IsSlice() {
				bind(as, allowRoots && n == stmt)
			} else {
				pointers = append(pointers, declaration{as, allowRoots && n == stmt})
			}
		})
	}
	for _, d := range pointers {
		bind(d.stmt, d.root)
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
		outer := ir.OuterValue(v.X)
		base := sharedProjection(outer)
		if base == nil {
			break
		}
		b := bindings.projection(outer)
		if b.owner == nil {
			break
		}
		// The only closure variable allowed here is the exact base
		// of a known binding. check verifies every capture edge.
		path := projectionPath{local: base, checkIndex: checkIndex}
		if at, ok := outer.(*ir.IndexExpr); ok {
			w := b.bounds()
			path.fromSlice = func(idx *ir.IndexExpr) loan {
				if idx == at {
					if r, ok := checkIndex(idx); ok && r.hi < uint64(w.length.min) {
						return r.access(whole(base), idx)
					}
				}
				return loan{}
			}
		}
		if !sharedField(v.X.Type()) || path.resolve(v.X).root != base.Canonical() {
			break
		}
		if path.fromSlice != nil {
			w := b.bounds()
			b.owner.elements = max(b.owner.elements, w.elements())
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
	if x.Type().IsSlice() {
		m, ok := rhs.(*ir.MakeExpr)
		if !ok {
			return nil
		}
		length, capacity, ok := fixedDimensions(m)
		if !ok || capacity*x.Type().Elem().Size() > ir.MaxStackVarSize {
			return nil
		}
		b.dimensions = extent{length, capacity}
		b.elements = length
		return b
	}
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
		bindings.inspect(fn, workers)
	}
}

func sharedProjection(n ir.Node) *ir.Name {
	if v := sharedSliceOperand(n); v != nil {
		x, _ := unslice(v).(*ir.Name)
		return x
	}
	return cellProjection(n)
}

// Resolve the same validated path for both inspection and rewriting.
func (bindings cellBindings) projection(n ir.Node) cellBinding {
	if x := cellProjection(n); x != nil {
		return bindings[x.Canonical()]
	}
	if operand := sharedSliceOperand(n); operand != nil {
		return bindings.slice(operand, nil)
	}
	return cellBinding{}
}

// The flow proof is local to one function. Build it lazily, only for
// windows whose subscripts need more than a local range check.
type cellInspector struct {
	bindings cellBindings
	fn       *ir.Func
	workers  workerRoots
	indices  cellIndices
}

func (bindings cellBindings) inspect(fn *ir.Func, workers workerRoots) {
	c := cellInspector{bindings: bindings, fn: fn, workers: workers}
	c.visit(fn)
}

// Check every occurrence before editing. A write to a binding, an
// address observation or an untracked alias invalidates the whole owner.
// The initializer of a root can itself read another candidate.
func (c *cellInspector) visit(n ir.Node) bool {
	bindings := c.bindings
	if b := bindings.projection(n); b.owner != nil {
		if idx, ok := n.(*ir.IndexExpr); ok {
			c.index(b, idx)
			return c.visit(idx.Index)
		}
		return false
	}
	var base ir.Node
	switch v := n.(type) {
	case *ir.AssignStmt:
		if x, ok := v.X.(*ir.Name); ok && x.Defn == v {
			if b := bindings[x].owner; b != nil {
				if b.root == x && b.init != nil {
					c.visit(b.init)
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
		if x := sharedProjection(ir.OuterValue(base)); x != nil {
			if b := bindings[x.Canonical()].owner; b != nil {
				b.invalid = true
			}
		}
	}
	// A read-only worker may take a value snapshot only if the whole
	// allocation is immutable through every alias, including in main.
	// Checked reborrow declarations above introduce no stores.
	storageTargets(n, func(dst ir.Node) {
		if x := sharedProjection(ir.OuterValue(dst)); x != nil {
			if b := bindings[x.Canonical()].owner; b != nil {
				b.changed = true
			}
		}
	})
	return ir.DoChildrenWithHidden(n, c.visit)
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
		t := x.Type().Elem()
		if x.Type().IsSlice() {
			// An extended view can expose spare capacity. Never
			// widen a dynamic check on the original slice.
			if !b.written || b.elements == 0 || b.checkLength && b.elements != b.dimensions.length {
				continue
			}
			t = types.NewArray(t, b.elements)
			types.CalcSize(t)
		}
		if !b.written && (!b.captured || b.changed || !childValue(t)) {
			continue
		}
		b.storage = main.NewLocal(as.Pos(), typecheck.LookupNum(".ownershipShared", len(main.Dcl)), t)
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
		b := bindings.projection(n)
		if b.owner == nil || b.owner.storage == nil {
			ir.EditChildrenWithHidden(n, edit)
			return n
		}
		if b.path != nil {
			return projectCell(n, edit(ir.DeepCopy(n.Pos(), b.path)))
		}
		if b.owner.root.Type().IsSlice() {
			w := b.bounds()
			switch v := n.(type) {
			case *ir.UnaryExpr:
				size := w.length
				if n.Op() == ir.OCAP {
					size = w.capacity
				}
				return size.value(fn, n.Pos())
			case *ir.IndexExpr:
				v.X = captureLocal(fn, b.owner.storage)
				v.Index = edit(v.Index)
				if w.start.max != 0 {
					i := typecheck.Conv(v.Index, types.Types[types.TINT])
					v.Index = typecheck.Expr(ir.NewBinaryExpr(v.Pos(), ir.OADD, i, w.start.value(fn, v.Pos())))
					if w.start.terms != nil {
						v.SetBounded(true)
					}
				}
				return v
			}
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
