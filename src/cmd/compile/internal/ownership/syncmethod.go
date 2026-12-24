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

// A method on a fixed synchronization record can name the same storage
// as its caller. Specialize by declaration and receiver identity, never
// by type alone. Each body goes through the ordinary field, guard and
// worker audits, including calls introduced by callback specialization.
type syncMethodKey struct {
	method *ir.Func
	root   *ir.Name
}

type syncMethods struct {
	pkg       *ir.Package
	read      func(*ir.Package, *ir.Func) *ir.Func
	methods   map[*ir.Func]bool
	instances map[syncMethodKey]*ir.Func
	locals    map[*ir.Name]*ir.AssignStmt
	roots     map[*ir.Name]*ir.Name
	bound     map[*ir.Name]*ir.Name
}

func bindSyncMethods(pkg *ir.Package, read func(*ir.Package, *ir.Func) *ir.Func) {
	records := syncRecords{channels: true, contains: make(map[*types.Type]bool)}
	p := syncMethods{pkg: pkg, read: read, methods: make(map[*ir.Func]bool)}
	for _, fn := range pkg.Funcs {
		r := fn.Type().Recv()
		if r == nil || !r.Type.IsPtr() || !records.aggregate(r.Type.Elem()) ||
			!concreteDeclaration(fn) || fn.Type().IsVariadic() || fn.Pragma&^ir.Noinline != 0 ||
			fn.Sym().Linkname != "" || ir.IsIntrinsicSym(fn.Sym()) || methodTemplateSignature(fn) {
			continue
		}
		p.methods[fn] = true
	}
	if len(p.methods) == 0 {
		return
	}
	p.instances = make(map[syncMethodKey]*ir.Func)
	p.locals = make(map[*ir.Name]*ir.AssignStmt)
	p.roots = make(map[*ir.Name]*ir.Name)
	p.bound = make(map[*ir.Name]*ir.Name)
	for _, x := range pkg.Externs {
		if x.Class == ir.PEXTERN && x.Sym().Pkg == types.LocalPkg && !types.IsExported(x.Sym().Name) &&
			x.Sym().Linkname == "" && x.Defn == nil && x.Embed == nil && records.aggregate(x.Type()) {
			p.roots[x] = x
		}
	}
	// A top-level declaration in a single-entry main has one
	// lifetime. Never hoist an initializer or merge loop iterations.
	for _, fn := range pkg.Funcs {
		if !frameMain(fn) || !entryFrame(fn) || ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OGOTO }) {
			continue
		}
		for _, stmt := range fn.Body {
			x := records.declaration(fn, stmt)
			if x == nil {
				continue
			}
			as := stmt.(*ir.AssignStmt)
			y := as.Y
			if y != nil && y.Op() == ir.OPTRLIT {
				y = y.(*ir.AddrExpr).X
			}
			if y == nil || y.Op() == ir.ONEW || inputLiteral(y) {
				p.locals[x] = as
			}
		}
	}
	if len(p.locals)+len(p.roots) == 0 {
		return
	}

	// The reader appends private copies and their nested closures. A
	// recursive method edge finds the already registered instance.
	for i := 0; i < len(pkg.Funcs); i++ {
		fn := pkg.Funcs[i]
		if !p.original(fn) {
			ir.EditChildrenWithHidden(fn, p.bind)
		}
	}
	if len(p.instances) == 0 {
		return
	}
	// The main package has no importers. Retire the entire method
	// set for a specialized receiver, including unused methods that
	// call another method on it. verifyTemplates rejects any reference
	// left without a checked instance.
	if base.Ctxt.Pkgpath == "main" {
		bound := make(map[*types.Type]bool)
		for key := range p.instances {
			bound[key.method.Type().Recv().Type.Elem()] = true
		}
		for fn := range p.methods {
			if bound[fn.Type().Recv().Type.Elem()] {
				markTemplate(pkg, fn)
			}
		}
	}
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool {
		for f := fn; f != nil; f = f.ClosureParent {
			if p.methods[f] && pkg.OwnershipTemplates[f] {
				fn.Body = nil
				return true
			}
		}
		return false
	})
	var inputs receiverInputs
	for _, fn := range pkg.Funcs {
		if frameMain(fn) {
			ir.WithFunc(fn, func() { inputs.declare(&p, fn) })
		}
	}
	for _, fn := range pkg.Funcs {
		p.rewrite(fn)
	}
	if len(inputs.order) > 0 && base.Errors() == 0 {
		inputs.lift(&p)
	}
}

func (p *syncMethods) original(fn *ir.Func) bool {
	for fn.ClosureParent != nil {
		fn = fn.ClosureParent
	}
	return p.methods[fn]
}

// Only a pure address of a private record or an already proven non-nil
// pointer can disappear from the argument list. A method value saves
// that address at binding time, so replacing the pointer is forbidden.
func (p *syncMethods) instance(sel *ir.SelectorExpr, recv ir.Node) *ir.Func {
	if sel.Selection == nil || sel.Prealloc != nil || len(sel.Init()) != 0 || len(recv.Init()) != 0 {
		return nil
	}
	name := ir.MethodExprName(sel)
	if name == nil || !p.methods[name.Func] || !types.Identical(recv.Type(), name.Type().Recv().Type) {
		return nil
	}
	x, _ := recv.(*ir.Name)
	if addr, ok := recv.(*ir.AddrExpr); ok && addr.Op() == ir.OADDR && addr.Prealloc == nil {
		x, _ = addr.X.(*ir.Name)
	}
	if x == nil {
		return nil
	}
	x = x.Canonical()
	root := p.roots[x]
	if root == nil {
		if p.locals[x] == nil {
			return nil
		}
		root = ir.NewNameAt(x.Pos(), typecheck.LookupNum(".syncReceiver", len(p.pkg.Externs)), recv.Type().Elem())
		root.Class = ir.PEXTERN
		p.pkg.Externs = append(p.pkg.Externs, root)
		p.roots[x] = root
	}
	key := syncMethodKey{name.Func, root}
	if fn := p.instances[key]; fn != nil {
		return fn
	}
	fn := p.read(p.pkg, name.Func)
	if fn == nil || len(fn.Dcl) == 0 || fn.Type().NumParams() != name.Type().NumParams()+1 || fn.Type().Param(0).Nname != fn.Dcl[0] ||
		!types.Identical(fn.Dcl[0].Type(), recv.Type()) || fn.Dcl[0].Addrtaken() {
		reject(sel, "cannot verify synchronization method receiver")
		return nil
	}
	delete(p.pkg.OwnershipMethodOrigins, fn)
	p.roots[fn.Dcl[0]] = root
	fn.Dcl = fn.Dcl[1:]
	sig := fn.Type()
	fn.Nname.SetType(types.NewSignature(nil, sig.Params()[1:], sig.Results()))
	p.instances[key] = fn
	markTemplate(p.pkg, name.Func)
	return fn
}

func (p *syncMethods) bind(n ir.Node) ir.Node {
	switch v := n.(type) {
	case *ir.CallExpr:
		if sel, ok := v.Fun.(*ir.SelectorExpr); ok && v.Op() == ir.OCALLFUNC && sel.Op() == ir.OMETHEXPR && len(v.Args) != 0 {
			if fn := p.instance(sel, v.Args[0]); fn != nil {
				v.Fun = fn.Nname
				v.Args = v.Args[1:]
				if fn.Type().NumResults() > 1 {
					v.SetType(fn.Type().ResultsTuple())
				}
			}
		}
	case *ir.SelectorExpr:
		if v.Op() == ir.OMETHVALUE {
			if fn := p.instance(v, v.X); fn != nil {
				if !types.Identical(v.Type(), fn.Type()) {
					reject(v, "invalid bound method signature")
					return n
				}
				return fn.Nname
			}
		}
	case *ir.AssignStmt:
		x, ok := v.X.(*ir.Name)
		if ok && v.Def && x.Defn == v && x.Class == ir.PAUTO && !x.IsClosureVar() && !x.AutoTemp() && recordDecl(v, x) &&
			v.Y != nil && v.Y.Op() == ir.OMETHVALUE && !ir.Reassigned(x) {
			if f, ok := p.bind(v.Y).(*ir.Name); ok && f.Class == ir.PFUNC && types.Identical(x.Type(), f.Type()) {
				p.bound[x] = f
				empty := ir.NewBlockStmt(v.Pos(), nil)
				empty.SetTypecheck(1)
				return empty
			}
		}
	}
	ir.EditChildrenWithHidden(n, p.bind)
	return n
}

func (p *syncMethods) rewrite(fn *ir.Func) {
	remove := func(x *ir.Name) bool {
		x = x.Canonical()
		return p.bound[x] != nil || p.roots[x] != nil && p.roots[x] != x
	}
	fn.Body = slices.DeleteFunc(fn.Body, func(n ir.Node) bool {
		as, ok := n.(*ir.AssignStmt)
		if !ok {
			return false
		}
		x, ok := as.X.(*ir.Name)
		return ok && remove(x) && p.locals[x] == as
	})
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if sel, ok := n.(*ir.SelectorExpr); ok && (sel.Op() == ir.ODOT || sel.Op() == ir.ODOTPTR) && len(sel.Init()) == 0 && sel.Prealloc == nil {
			if x, ok := sel.X.(*ir.Name); ok {
				if root := p.roots[x.Canonical()]; root != nil {
					return projectCell(sel, root)
				}
			}
		}
		if x, ok := n.(*ir.Name); ok {
			if f := p.bound[x.Canonical()]; f != nil {
				return f
			}
			if remove(x) {
				reject(n, "synchronization receiver must remain bound to one record")
			}
			return n
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	ir.EditChildrenWithHidden(fn, edit)
	fn.Dcl = slices.DeleteFunc(fn.Dcl, remove)
	fn.ClosureVars = slices.DeleteFunc(fn.ClosureVars, remove)
}
