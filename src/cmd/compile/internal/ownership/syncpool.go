// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

func poolType(t *types.Type) bool {
	return t != nil && t.IsStruct() && t.Sym() != nil && t.Sym().Pkg.Path == "sync" && t.Sym().Name == "Pool"
}

func poolMethod(fn *ir.Func) string {
	t := snapshotReceiver(fn, "sync", poolType)
	if t == nil || !mutexType(t.Field(0).Type) || t.Field(1).Sym.Name != "New" {
		return ""
	}
	sig := fn.Type()
	factory := t.Field(1).Type
	if factory.Kind() != types.TFUNC || factory.NumParams() != 0 || factory.NumResults() != 1 || !factory.Result(0).Type.IsEmptyInterface() {
		return ""
	}
	_, op := types.SplitMethSuffix(fn.Sym().Name)
	switch op {
	case ".Get":
		if sig.NumParams() == 0 && sig.NumResults() == 1 && sig.Result(0).Type.IsEmptyInterface() {
			return "Get"
		}
	case ".Put":
		if sig.NumParams() == 1 && sig.Param(0).Type.IsEmptyInterface() && sig.NumResults() == 0 {
			return "Put"
		}
	}
	return ""
}

// Pool permits eviction on any Put. Keep one reusable object in typed
// storage. Swapping a private value with an empty slot is equivalent to
// transferring its pointer only after excluding aliases and identity uses.
type poolSlot struct {
	publicationStorage
	elem    *types.Type
	factory *ir.Func
	full    *ir.Name
}

type checkout struct {
	pool      *poolSlot
	owner, ok *ir.Name
}

type poolPlan struct {
	slots     map[*ir.Name]*poolSlot
	order     []*ir.Name
	defs      map[ir.Node]bool
	gets      map[ir.Node]checkout
	puts      map[ir.Node]*poolSlot
	moves     map[ir.Node]*ir.Name
	owners    ir.NameSet
	factories map[*ir.Func]bool
}

func (s *poolSlot) accept(t *types.Type) bool {
	if !t.IsPtr() || t.Sym() != nil || t.HasShape() || !sharedField(t.Elem()) {
		return false
	}
	if s.elem != nil {
		return types.IdenticalStrict(s.elem, t.Elem())
	}
	s.elem = t.Elem()
	return true
}

// On a miss a pool with New may omit the call only if the complete
// factory is a fresh zero allocation. Never skip user initialization,
// a side effect, or a reference to an existing object.
func (s *poolSlot) initializer(n ir.Node) bool {
	if n == nil {
		return true
	}
	lit, ok := n.(*ir.CompLitExpr)
	if !ok || lit.Op() != ir.OSTRUCTLIT || len(lit.Init()) != 0 || len(lit.List) > 1 {
		return false
	}
	if len(lit.List) == 0 {
		return true
	}
	field, ok := lit.List[0].(*ir.StructKeyExpr)
	if !ok || field.Field != lit.Type().Field(1) || len(field.Init()) != 0 {
		return false
	}
	cl, ok := field.Value.(*ir.ClosureExpr)
	if !ok || len(cl.Init()) != 0 || cl.Prealloc != nil {
		return false
	}
	f := cl.Func
	if f.OClosure != cl || len(f.ClosureVars) != 0 || len(f.Body) != 1 || f.Pragma != 0 {
		return false
	}
	ret, ok := f.Body[0].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 {
		return false
	}
	box, ok := ret.Results[0].(*ir.ConvExpr)
	if !ok || box.Op() != ir.OCONVIFACE || len(box.Init()) != 0 || len(box.X.Init()) != 0 || !s.accept(box.X.Type()) {
		return false
	}
	switch v := box.X.(type) {
	case *ir.UnaryExpr:
		if v.Op() != ir.ONEW || v.X.Op() != ir.OTYPE {
			return false
		}
	case *ir.AddrExpr:
		value, ok := v.X.(*ir.CompLitExpr)
		if !ok || v.Op() != ir.OPTRLIT || v.Prealloc != nil || len(value.Init()) != 0 || len(value.List) != 0 {
			return false
		}
	default:
		return false
	}
	s.factory = f
	return true
}

func (p *poolPlan) declare(x *ir.Name, as *ir.AssignStmt) {
	s := new(poolSlot)
	if as != nil {
		if !s.initializer(as.Y) {
			reject(as, "sync.Pool.New must return a fresh zeroed object without side effects")
			return
		}
		p.defs[as] = true
		if s.factory != nil {
			p.factories[s.factory] = true
		}
	}
	p.slots[x] = s
	p.order = append(p.order, x)
}

// Require a single storage location for the lifetime of all users.
// Globals must be private to this compilation, including generic bodies
// which importers might instantiate after the pool has been replaced.
func (p *poolPlan) declarations(pkg *ir.Package) {
	private := func(x *ir.Name) bool {
		return x.Class == ir.PEXTERN && x.Sym().Pkg == types.LocalPkg && !types.IsExported(x.Sym().Name) &&
			x.Sym().Linkname == "" && x.Embed == nil && !pkg.OwnershipGenericGlobals[x.Sym().Name]
	}
	for _, x := range pkg.Externs {
		if poolType(x.Type()) && private(x) && x.Defn == nil {
			p.declare(x, nil)
		}
	}
	for _, fn := range pkg.Funcs {
		global := fn.IsPackageInit()
		if !global && !frameMain(fn) {
			continue
		}
		checkedEntry := false
		for _, n := range fn.Body {
			as, ok := n.(*ir.AssignStmt)
			if !ok || as.Op() != ir.OAS {
				continue
			}
			x, ok := as.X.(*ir.Name)
			if !ok || !poolType(x.Type()) || x.AutoTemp() || ir.IsBlank(x) {
				continue
			}
			if global {
				if !private(x) || x.Defn != as || len(as.Init()) != 0 {
					continue
				}
			} else {
				if x.Class != ir.PAUTO || !sourceName(fn, x) || !recordDecl(as, x) || x.Sym().Linkname != "" {
					continue
				}
				// var p sync.Pool has no defining expression.
				if x.Defn != as && (x.Defn != nil || as.Y != nil) {
					continue
				}
				if !checkedEntry {
					if !entryFrame(fn) || functionReferences(pkg)[fn] != 0 || ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OGOTO }) {
						reject(as, "sync.Pool requires a stable entry frame")
						return
					}
					checkedEntry = true
				}
			}
			p.declare(x, as)
		}
	}
}

// All uses must agree on a single dynamic type, even when different
// goroutines perform the Put and the corresponding Get.
func (p *poolPlan) collect(fn *ir.Func, stmt ir.Node) {
	var test *ir.TypeAssertExpr
	var x, flag *ir.Name
	switch v := stmt.(type) {
	case *ir.AssignStmt:
		if !v.Def {
			return
		}
		x, _ = v.X.(*ir.Name)
		if x == nil || !recordDecl(v, x) {
			return
		}
		test, _ = v.Y.(*ir.TypeAssertExpr)
		if test == nil || !snapshotAssertion(test) {
			return
		}
	case *ir.AssignListStmt:
		if len(v.Rhs) != 2 || !freshBindings(fn, v) || ir.IsBlank(v.Lhs[0]) || ir.IsBlank(v.Lhs[1]) {
			return
		}
		test = guardedAssertion(fn, v)
		if test == nil {
			return
		}
		x, flag = v.Lhs[0].(*ir.Name), v.Lhs[1].(*ir.Name)
	case *ir.CallExpr:
		root, op := snapshotCall(v, poolType, poolMethod)
		if op != "Put" {
			return
		}
		slot := p.slots[root]
		box, ok := v.Args[1].(*ir.ConvExpr)
		if slot == nil || !ok || box.Op() != ir.OCONVIFACE || len(box.Init()) != 0 {
			reject(v, "sync.Pool.Put requires a stable pool and an owned pointer")
			return
		}
		x, ok = box.X.(*ir.Name)
		if !ok || x.Class != ir.PAUTO || !sourceName(fn, x) || !slot.accept(x.Type()) {
			reject(v, "sync.Pool.Put requires a local owner of the pool's element type")
			return
		}
		p.puts[stmt], p.moves[stmt] = slot, x
		p.owners.Add(x)
		return
	default:
		return
	}
	call, ok := test.X.(*ir.CallExpr)
	if !ok {
		return
	}
	root, op := snapshotCall(call, poolType, poolMethod)
	if op != "Get" {
		return
	}
	s := p.slots[root]
	if s == nil || x.Defn != stmt || x.Class != ir.PAUTO || !sourceName(fn, x) || !s.accept(test.Type()) || !types.IdenticalStrict(x.Type(), test.Type()) {
		reject(test, "sync.Pool.Get requires a fresh owner of the pool's element type")
		return
	}
	if s.factory == nil && flag == nil {
		reject(test, "sync.Pool.Get may be empty; use a comma-ok assertion")
		return
	}
	p.gets[stmt] = checkout{s, x, flag}
	p.owners.Add(x)
}

func lowerPools(pkg *ir.Package) {
	p := poolPlan{
		slots: make(map[*ir.Name]*poolSlot), defs: make(map[ir.Node]bool),
		factories: make(map[*ir.Func]bool), gets: make(map[ir.Node]checkout),
		puts: make(map[ir.Node]*poolSlot), moves: make(map[ir.Node]*ir.Name),
	}
	p.declarations(pkg)
	if base.Errors() != 0 || len(p.slots) == 0 {
		return
	}
	for _, fn := range pkg.Funcs {
		visitStatements(fn, func(stmt ir.Node) { p.collect(fn, stmt) })
	}
	if base.Errors() != 0 {
		return
	}
	for _, fn := range pkg.Funcs {
		p.verify(fn)
		if base.Errors() != 0 {
			return
		}
	}
	for _, x := range p.order {
		s := p.slots[x]
		if s.elem == nil {
			continue
		}
		id := s.allocate(pkg, x, "pool.", s.elem, x.Type().Field(0).Type)
		if s.factory == nil {
			s.full = ir.NewNameAt(x.Pos(), typecheck.LookupNum("pool.full", id), types.Types[types.TBOOL])
			s.full.Class = ir.PEXTERN
			pkg.Externs = append(pkg.Externs, s.full)
		}
	}
	// Retype all checkouts together after validating every original
	// use, before constructing addresses of their private storage.
	for _, c := range p.gets {
		c.owner.SetType(c.pool.elem)
	}
	dropped := func(fn *ir.Func) bool { return p.factories[fn] }
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, dropped)
	remove := func(x *ir.Name) bool { return p.slots[x.Canonical()] != nil }
	pkg.Externs = slices.DeleteFunc(pkg.Externs, remove)
	for _, fn := range pkg.Funcs {
		fn.Closures = slices.DeleteFunc(fn.Closures, dropped)
		fn.ClosureVars = slices.DeleteFunc(fn.ClosureVars, remove)
		fn.Dcl = slices.DeleteFunc(fn.Dcl, remove)
		ir.WithFunc(fn, func() { p.rewrite(fn) })
	}
}
