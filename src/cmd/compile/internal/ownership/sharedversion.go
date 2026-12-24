// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/staticinit"
	"cmd/compile/internal/typecheck"
)

// A version is a non-nil, immutable object. A pointer assignment can
// publish a new object or keep an older one alive in a reader. Copy
// the payload at each assignment, and carry the allocation ordinal
// with it when any observer in the component can compare pointers.
//
// This is a representation proof only. The ordinary guard and join
// checks must still account for every read and write of the shared slot.
type versionSlot struct {
	copies                        []*versionSlot // undirected representation constraints
	sources                       []*versionSlot // values assigned to this slot
	stores                        map[*ir.AssignStmt]ir.Node
	shared, replaced, initialized bool
	published                     bool    // atomic input or result, including a single immutable binding
	storage                       ir.Node // private package cell or snapshot expression
	invalid, seen                 bool
	identity                      versionIdentity
	group                         *versionGroup // non-nil only after proving the entire component
}

type versionSlots map[ir.Node]*versionSlot

func (s *versionSlot) connect(other *versionSlot) {
	s.copies = append(s.copies, other)
	other.copies = append(other.copies, s)
}

func (slots versionSlots) lookup(n ir.Node) *versionSlot {
	if x, ok := n.(*ir.Name); ok {
		n = x.Canonical()
	}
	return slots[n]
}

// Prove a whole connected component at once. A later store can connect
// aliases in either direction, including across a loop backedge.
// During atomic lowering only select components touching an atomic
// operation. Other captures still need record and alias analysis.
func (slots versionSlots) selectComponents(atomicOnly bool) bool {
	changed := false
	var component []*versionSlot
	for _, start := range slots {
		if start.seen || !start.published && (atomicOnly || !start.shared || !start.replaced) {
			continue
		}
		start.seen = true
		component = append(component[:0], start)
		valid := true
		for i := 0; i < len(component); i++ {
			s := component[i]
			if s.invalid || !s.initialized {
				valid = false
			}
			for _, next := range s.copies {
				if !next.seen {
					next.seen = true
					component = append(component, next)
				}
			}
		}
		if valid {
			for _, s := range component {
				s.group = new(versionGroup)
			}
			changed = true
		}
	}
	return changed
}

func (slots versionSlots) store(fn *ir.Func, as *ir.AssignStmt, s *versionSlot) bool {
	x := as.X.(*ir.Name)
	src := as.Y
	if as.Op() != ir.OAS || src == nil || src.Type() != x.Type() {
		return false
	}
	// A package initializer was proved constant and ordered before
	// collecting any aliases. It is not a replacement.
	if _, ok := s.stores[as]; ok {
		if s.initialized {
			s.invalid = true
		}
		s.initialized = true
		return true
	}
	if as.Def {
		if s.initialized || x.Defn != as || !recordDecl(as, x) {
			return false
		}
		s.initialized = true
	} else {
		if len(as.Init()) != 0 {
			return false
		}
		s.replaced = true
	}
	if from := slots.lookup(src); from != nil {
		s.connect(from)
		s.sources = append(s.sources, from)
		return true
	}
	fresh := localCell(fn, x, src)
	if fresh == nil {
		return false
	}
	if s.stores == nil {
		s.stores = make(map[*ir.AssignStmt]ir.Node)
	}
	s.stores[as] = fresh.init
	return true
}

// Every occurrence must be a direct copy, a fresh assignment or a
// projection. Check the entire destination of each write as well as
// its operands. An address or array slice can hide a later mutation.
func (slots versionSlots) inspect(fn *ir.Func, p *publicationPlan) {
	invalidate := func(dst ir.Node) {
		if x := projectionBase(ir.OuterValue(dst)); x != nil {
			if s := slots.lookup(x); s != nil {
				s.invalid = true
			}
		}
	}
	var visit func(ir.Node) bool
	// A read-modify-write returns a snapshot but also evaluates a
	// replacement. Its argument can itself observe other snapshots.
	var input func(*versionSlot)
	operands := func(op *publicationOp) {
		for _, arg := range op.inputs {
			if arg.slot != nil {
				input(arg.slot)
			} else if arg.initial != nil {
				visit(arg.initial)
			}
		}
	}
	input = func(s *versionSlot) {
		if s != nil {
			if call, ok := s.storage.(*ir.CallExpr); ok {
				operands(p.ops[call])
			}
		}
	}
	visit = func(n ir.Node) bool {
		switch v := n.(type) {
		case *ir.BinaryExpr:
			if p != nil && (v.Op() == ir.OEQ || v.Op() == ir.ONE) && len(v.Init()) == 0 && v.RType == nil && v.X.Type() == v.Y.Type() {
				x, y := slots.lookup(v.X), slots.lookup(v.Y)
				if x != nil && y != nil {
					x.connect(y)
					x.identity.observed = true
					if p.comparisons == nil {
						p.comparisons = make(map[*ir.BinaryExpr]*versionSlot)
					}
					p.comparisons[v] = x
					input(x)
					input(y)
					return false
				}
			}
		case *ir.AssignStmt:
			if s := slots.lookup(v.X); s != nil && slots.store(fn, v, s) {
				// The destination and any copy source are already accounted for.
				// A fresh initializer may still contain other version reads.
				if src := s.stores[v]; src != nil {
					visit(src)
				} else {
					input(slots.lookup(v.Y))
				}
				return false
			}
		case *ir.Name, *ir.CallExpr:
			if call, ok := v.(*ir.CallExpr); ok && p != nil {
				if op := p.ops[call]; op != nil && (op.method == "Store" || op.method == "CompareAndSwap") {
					operands(op)
					return false
				}
			}
			if s := slots.lookup(v); s != nil {
				s.invalid = true
				return false
			}
		case *ir.SliceExpr:
			invalidate(v.X)
		}
		if s := slots.lookup(projectionBase(n)); s != nil {
			input(s)
			return false
		}
		storageTargets(n, invalidate)
		return ir.DoChildrenWithHidden(n, visit)
	}
	for _, stmt := range fn.Body {
		visit(stmt)
	}
}

func (slots versionSlots) locals(fn *ir.Func) {
	for _, x := range fn.Dcl {
		as, ok := x.Defn.(*ir.AssignStmt)
		if !ok || !as.Def || as.X != x || recordLocal(fn, as) != x || !recordDecl(as, x) {
			continue
		}
		t := x.Type()
		if pointer(t) && t.Sym() == nil && !t.HasShape() && packageField(t.Elem()) {
			slots[x] = new(versionSlot)
		}
	}
}

// A private package slot starts with a constant initializer. Keep its
// source symbol out of the transformed ABI, as for stable static cells.
func normalizeStaticVersions(pkg *ir.Package, cells cellBindings) {
	slots := make(versionSlots)
	for x, b := range cells {
		init := x.Defn.(*ir.AssignStmt)
		slots[x] = &versionSlot{shared: true, stores: map[*ir.AssignStmt]ir.Node{init: b.owner.init}}
	}
	for _, fn := range pkg.Funcs {
		slots.locals(fn)
	}
	slots.collect(pkg, nil, nil, nil)
	if !slots.selectComponents(false) {
		return
	}
	// Allocate in declaration order to preserve deterministic names.
	for _, x := range pkg.Externs {
		if s := slots[x]; s != nil && s.group != nil {
			cell := staticinit.StaticName(x.Type().Elem())
			cell.SetPos(x.Pos())
			cell.Defn = x.Defn
			s.storage = cell
			delete(cells, x)
		}
	}
	pkg.Externs = slices.DeleteFunc(pkg.Externs, func(x *ir.Name) bool { return slots[x] != nil && slots[x].group != nil })
	slots.apply(pkg, nil, nil)
}

func (tasks *taskChecks) normalizeSharedVersions(pkg *ir.Package, main *ir.Func, workers workerRoots, written map[*ir.Name]bool) {
	slots := make(versionSlots)
	plan := publicationPlan{slots: slots}
	slots.locals(main)
	for fn := range workers {
		slots.locals(fn)
	}
	slots.collect(pkg, main, workers, &plan)
	if slots.selectComponents(false) && plan.identities(main, workers, nil, tasks.cycles) {
		slots.apply(pkg, written, &plan)
	}
}

func (slots versionSlots) collect(pkg *ir.Package, main *ir.Func, workers workerRoots, p *publicationPlan) {
	if len(slots) == 0 {
		return
	}
	for _, fn := range pkg.Funcs {
		for _, v := range fn.ClosureVars {
			if s := slots.lookup(v); s != nil {
				s.shared = true
				if v.Canonical().Curfn != main || !workers.captures(fn, v) || v.Addrtaken() {
					s.invalid = true
				}
			}
		}
		slots.inspect(fn, p)
	}
}

func (slots versionSlots) apply(pkg *ir.Package, written map[*ir.Name]bool, p *publicationPlan) {
	// Fix all names, including closure operands, before changing projections.
	for key, s := range slots {
		if s.group == nil || s.storage != nil {
			continue
		}
		x := key.(*ir.Name)
		if s.identity.layout != nil {
			x.SetType(s.identity.layout)
		} else {
			x.SetType(x.Type().Elem())
		}
		if s.shared && s.replaced {
			written[x] = true
		}
	}
	for _, fn := range pkg.Funcs {
		for _, v := range fn.ClosureVars {
			if s := slots.lookup(v); s != nil && s.group != nil {
				v.SetType(v.Canonical().Type())
			}
		}
		ir.WithFunc(fn, func() { slots.rewrite(fn, p) })
	}
	if p != nil {
		p.reachingStores()
	}
	slots.proveVersions(pkg)
}

func (slots versionSlots) rewrite(fn *ir.Func, p *publicationPlan) {
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if p != nil {
			switch v := n.(type) {
			case *ir.CallExpr:
				if op := p.ops[v]; op != nil {
					return p.lower(v, op, edit)
				}
			case *ir.BinaryExpr:
				if s := p.comparisons[v]; s != nil && s.group != nil {
					v.X = versionPart(edit(v.X), 1)
					v.Y = versionPart(edit(v.Y), 1)
					return v
				}
			}
		}
		if s := slots.lookup(n); s != nil && s.storage != nil {
			return edit(s.storage)
		}
		if as, ok := n.(*ir.AssignStmt); ok {
			if s := slots.lookup(as.X); s != nil && s.group != nil {
				if init, fresh := s.stores[as]; fresh {
					if init == nil {
						t := as.X.Type()
						if s.identity.layout != nil {
							t = s.identity.layout.Field(0).Type
						}
						if s.storage != nil {
							t = s.storage.Type()
						}
						init = typecheck.Expr(ir.NewZero(as.Pos(), t))
					}
					if s.identity.layout != nil {
						init = p.wrap(as.Y, init, s.identity.layout)
					}
					as.Y = init
				}
			}
		}
		if x := projectionBase(n); x != nil {
			if s := slots.lookup(x); s != nil && s.group != nil {
				if s.storage != nil {
					x = edit(s.storage)
				}
				if s.identity.layout != nil {
					x = versionPart(x, 0)
				}
				return projectCell(n, x)
			}
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	ir.EditChildrenWithHidden(fn, edit)
}
