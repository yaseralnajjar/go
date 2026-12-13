// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"slices"
)

// A factory returning only a function literal can build its environment
// in the caller. Each binding owns a fresh set of scalar slots. Calls
// borrow those slots for exactly one invocation of the lifted function.
type closureFactory struct {
	entry    *ir.Func
	captures []int // parameter indices in closure capture order
}

func returnedClosure(fn *ir.Func) *closureFactory {
	if !concreteBody(fn) || types.IsExported(fn.Sym().Name) || fn.Sym().Linkname != "" ||
		fn.Pragma&^ir.Noinline != 0 || fn.Type().IsVariadic() || fn.Type().NumResults() != 1 ||
		fn.Type().Result(0).Sym != nil || len(fn.Body) != 1 {
		return nil
	}
	ret, ok := fn.Body[0].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 {
		return nil
	}
	lit, ok := ret.Results[0].(*ir.ClosureExpr)
	if !ok || len(lit.Init()) != 0 || lit.Func.ClosureParent != fn || !callbackSignature(lit.Func) || len(lit.Func.ClosureVars) == 0 {
		return nil
	}
	// A nested closure would have a second environment to rewrite.
	if ir.Any(lit.Func, func(n ir.Node) bool { return n.Op() == ir.OCLOSURE }) {
		return nil
	}
	args := make(map[*ir.Name]int)
	for i, p := range fn.Type().Params() {
		if !scalar(p.Type) {
			return nil
		}
		args[p.Nname.(*ir.Name)] = i
	}
	f := &closureFactory{entry: lit.Func}
	for _, v := range lit.Func.ClosureVars {
		i, ok := args[v.Outer]
		if !ok {
			return nil
		}
		f.captures = append(f.captures, i)
	}
	return f
}

func lowerClosureResults(pkg *ir.Package) {
	var factories map[*ir.Func]*closureFactory
	for _, fn := range pkg.Funcs {
		if f := returnedClosure(fn); f != nil {
			if factories == nil {
				factories = make(map[*ir.Func]*closureFactory)
			}
			factories[fn] = f
			liftScalarCaptures(f.entry)
			f.entry.OClosure = nil
			f.entry.ClosureParent = nil
		}
	}
	if len(factories) == 0 {
		return
	}
	// A factory has no code other than constructing its environment.
	// Verify that no reference to the old signature survives, including
	// references through implicit operands and uncalled functions.
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool { return factories[fn] != nil })
	for _, fn := range pkg.Funcs {
		ir.WithFunc(fn, func() { lowerClosureBindings(fn, factories) })
	}
}

func lowerClosureBindings(fn *ir.Func, factories map[*ir.Func]*closureFactory) {
	type binding struct {
		f     *closureFactory
		slots ir.Nodes
	}
	var bindings map[*ir.Name]binding
	var visit func(ir.Node) bool
	visit = func(n ir.Node) bool {
		switch x := n.(type) {
		case *ir.Name:
			if factories[x.Func] != nil || bindings[x].f != nil {
				reject(x, "returned closure requires a direct call through a local binding")
			}
		case *ir.ClosureExpr:
			for _, v := range x.Func.ClosureVars {
				if bindings[v.Canonical()].f != nil {
					reject(x, "returned closure cannot be captured")
				}
			}
		case *ir.GoDeferStmt:
			if call, ok := x.Call.(*ir.CallExpr); ok && x.Op() == ir.OGO {
				if name, ok := call.Fun.(*ir.Name); ok && bindings[name].f != nil {
					reject(x, "returned closure cannot be launched as a goroutine")
				}
			}
		case *ir.CallExpr:
			name, _ := x.Fun.(*ir.Name)
			if b := bindings[name]; b.f != nil && x.Op() == ir.OCALLFUNC && x.RType == nil {
				args := make(ir.Nodes, 0, len(b.f.captures)+len(x.Args))
				for _, i := range b.f.captures {
					args.Append(ir.NewAddrExpr(x.Pos(), b.slots[i]))
				}
				x.Fun = b.f.entry.Nname
				x.Args = append(args, x.Args...)
			}
		}
		return ir.DoChildrenWithHidden(n, visit)
	}
	for i, stmt := range fn.Body {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || !as.Def || !concreteBody(fn) {
			visit(stmt)
			continue
		}
		name, _ := as.X.(*ir.Name)
		f := factories[directTarget(as.Y)]
		if f == nil || name == nil || name.Class != ir.PAUTO || name.Defn != as || name.Addrtaken() || name.AutoTemp() || name.Curfn != fn {
			visit(stmt)
			continue
		}
		call := as.Y.(*ir.CallExpr)
		if len(call.Init()) != 0 || len(call.Args) != call.Fun.Type().NumParams() || call.GoDefer || call.RType != nil {
			reject(call, "unsupported closure factory arguments")
			continue
		}
		for _, init := range as.Init() {
			if d, ok := init.(*ir.Decl); !ok || d.X != name || len(d.Init()) != 0 {
				reject(init, "unsupported closure factory initializer")
			}
		}
		slots := make(ir.Nodes, len(call.Args))
		def := ir.NewAssignListStmt(as.Pos(), ir.OAS2, slots, call.Args)
		def.Def = true
		for j, p := range call.Fun.Type().Params() {
			slot := fn.NewLocal(as.Pos(), typecheck.LookupNum(".environment", len(fn.Dcl)), p.Type)
			slot.Defn = def
			slots[j] = slot
			def.PtrInit().Append(ir.NewDecl(as.Pos(), ir.ODCL, slot))
		}
		fn.Body[i] = typecheck.Stmt(def)
		visit(fn.Body[i])
		if bindings == nil {
			bindings = make(map[*ir.Name]binding)
		}
		bindings[name] = binding{f, slots}
	}
	if len(bindings) != 0 {
		fn.Dcl = slices.DeleteFunc(fn.Dcl, func(x *ir.Name) bool { return bindings[x].f != nil })
	}
}
