// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"slices"
)

// A factory returning only a function literal can build its environment
// in the caller. Each binding owns a fresh set of typed slots. Calls
// borrow those slots for exactly one invocation of the lifted function.
type closureFactory struct {
	entry    *ir.Func
	borrowed bool
	captures []int // parameter indices in closure capture order
}

func closureFactorySignature(fn *ir.Func) bool {
	t := fn.Type()
	if t.Recv() != nil || t.IsVariadic() || t.HasShape() || t.NumResults() != 1 ||
		t.Result(0).Sym != nil || !callbackType(t.Result(0).Type) || fn.Sym().Linkname != "" ||
		fn.Pragma&^ir.Noinline != 0 || ir.IsIntrinsicSym(fn.Sym()) {
		return false
	}
	for _, p := range t.Params() {
		if !ValueCapture(p.Type) && !pointer(p.Type) && !view(p.Type) && !p.Type.IsString() {
			return false
		}
	}
	return true
}

func returnedClosure(fn *ir.Func) *closureFactory {
	if !concreteBody(fn) || !closureFactorySignature(fn) || len(fn.Body) != 1 {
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
	f := &closureFactory{entry: lit.Func}
	args := make(map[*ir.Name]int)
	for i, p := range fn.Type().Params() {
		x, ok := p.Nname.(*ir.Name)
		if !ok || x == nil {
			return nil
		}
		if !ValueCapture(p.Type) {
			// A lifted call can change the pointee. Replacing the
			// header itself would lose state at the next call.
			if ir.Reassigned(x) {
				return nil
			}
			f.borrowed = true
		}
		args[x] = i
	}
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
			markTemplate(pkg, fn)
			liftEnvironment(f.entry, func(v *ir.Name) bool { return ValueCapture(v.Type()) })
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
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool {
		if factories[fn] == nil {
			return false
		}
		fn.Body = nil
		return true
	})
	for _, fn := range pkg.Funcs {
		ir.WithFunc(fn, func() { lowerClosureBindings(fn, factories) })
	}
}

func lowerClosureBindings(fn *ir.Func, factories map[*ir.Func]*closureFactory) {
	type binding struct {
		f     *closureFactory
		slots ir.Nodes
		init  ir.Nodes
	}
	var bindings map[*ir.Name]binding
	var writers captureWriters
	var assigned ir.ReassignOracle
	for _, stmt := range fn.Body {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || !as.Def || !concreteBody(fn) {
			continue
		}
		name, _ := as.X.(*ir.Name)
		f := factories[directTarget(as.Y)]
		if f == nil || name == nil || name.Class != ir.PAUTO || name.Defn != as || name.Addrtaken() || name.AutoTemp() || name.Curfn != fn {
			continue
		}
		call := as.Y.(*ir.CallExpr)
		if len(call.Init()) != 0 || len(call.Args) != call.Fun.Type().NumParams() || call.GoDefer ||
			call.IsDDD || call.DeferAt != nil || len(call.KeepAlive) != 0 || call.RType != nil {
			reject(call, "unsupported closure factory arguments")
			return
		}
		for _, init := range as.Init() {
			if d, ok := init.(*ir.Decl); !ok || d.X != name || len(d.Init()) != 0 {
				reject(init, "unsupported closure factory initializer")
				return
			}
		}
		if bindings == nil {
			bindings = make(map[*ir.Name]binding)
			writers = make(captureWriters)
			assigned.Init(fn)
		}
		for _, arg := range call.Args {
			if !ValueCapture(arg.Type()) && !stableCapture(fn, arg, &assigned) {
				reject(arg, "borrowed closure argument requires a stable local or constant")
				return
			}
		}
		for _, i := range f.captures {
			writers.borrow(name, call.Args[i])
		}
		slots, init := bindFactoryArguments(fn, call)
		bindings[name] = binding{f, slots, init}
	}
	if !writers.check(fn) {
		return
	}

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
			if call, ok := x.Call.(*ir.CallExpr); ok {
				if name, ok := call.Fun.(*ir.Name); ok && bindings[name].f != nil {
					if x.Op() == ir.OGO {
						reject(x, "returned closure cannot be launched as a goroutine")
					} else if bindings[name].f.borrowed {
						reject(x, "returned closure with borrowed arguments cannot be deferred")
					}
				}
			}
		case *ir.CallExpr:
			name, _ := x.Fun.(*ir.Name)
			if b := bindings[name]; b.f != nil && x.Op() == ir.OCALLFUNC && x.RType == nil {
				args := make(ir.Nodes, 0, len(b.f.captures)+len(x.Args))
				for _, i := range b.f.captures {
					arg := b.slots[i]
					if ValueCapture(arg.Type()) {
						arg = ir.NewAddrExpr(x.Pos(), arg)
					}
					args.Append(arg)
				}
				x.Fun = b.f.entry.Nname
				x.Args = append(args, x.Args...)
				if typecheck.Target.OwnershipClosureCalls == nil {
					typecheck.Target.OwnershipClosureCalls = make(map[*ir.Func]map[*ir.CallExpr]*ir.Func)
				}
				calls := typecheck.Target.OwnershipClosureCalls
				if calls[fn] == nil {
					calls[fn] = make(map[*ir.CallExpr]*ir.Func)
				}
				calls[fn][x] = b.f.entry
			}
		}
		return ir.DoChildrenWithHidden(n, visit)
	}
	var body ir.Nodes
	for _, stmt := range fn.Body {
		if as, ok := stmt.(*ir.AssignStmt); ok {
			if x, ok := as.X.(*ir.Name); ok && x.Defn == as && bindings[x].f != nil {
				for _, n := range bindings[x].init {
					visit(n)
					body.Append(n)
				}
				continue
			}
		}
		visit(stmt)
		if bindings != nil {
			body.Append(stmt)
		}
	}
	if len(bindings) != 0 {
		fn.Body = body
		fn.Dcl = slices.DeleteFunc(fn.Dcl, func(x *ir.Name) bool { return bindings[x].f != nil })
	}
}

// Keep value arguments in a parallel assignment so their evaluation
// order is unchanged. The remaining arguments must be stable names,
// constant strings or local addresses. Give each its own declaration
// so ordinary move, reborrow and snapshot analysis see every use.
func bindFactoryArguments(fn *ir.Func, call *ir.CallExpr) (slots, init ir.Nodes) {
	return bindFactory(fn, call, -1, false)
}

// link, when present, is the destination's unchanged head or nil. Keep
// its identity so the ordinary push check sees the original owner.
func bindFactory(fn *ir.Func, call *ir.CallExpr, link int, shape bool) (slots, init ir.Nodes) {
	// Calls inside interface conversions must stay ordered relative
	// to scalar arguments. The caller checks that all earlier reads
	// can be saved before a subsequent call.
	ordered := interfaceInputs(call.Fun.Type())
	pos := call.Pos()
	values := ir.NewAssignListStmt(pos, ir.OAS2, nil, nil)
	values.Def = true
	for i, p := range call.Fun.Type().Params() {
		arg := call.Args[i]
		if i == link || shape && i == 0 {
			slots.Append(arg)
			continue
		}
		typ := p.Type
		if shape && typ.HasShape() {
			typ = arg.Type()
		}
		slot := fn.NewLocal(pos, typecheck.LookupNum(".environment", len(fn.Dcl)), typ)
		slots.Append(slot)
		decl := ir.NewDecl(pos, ir.ODCL, slot)
		if !ordered && ValueCapture(p.Type) {
			slot.Defn = values
			values.Lhs.Append(slot)
			values.Rhs.Append(arg)
			values.PtrInit().Append(decl)
			continue
		}
		as := ir.NewAssignStmt(pos, slot, arg)
		as.Def = true
		slot.Defn = as
		as.PtrInit().Append(decl)
		init.Append(typecheck.Stmt(as))
	}
	if len(values.Lhs) != 0 {
		init = append(ir.Nodes{typecheck.Stmt(values)}, init...)
	}
	return slots, init
}

func stableCapture(fn *ir.Func, arg ir.Node, assigned *ir.ReassignOracle) bool {
	if len(arg.Init()) != 0 {
		return false
	}
	if staticText(arg) {
		return true
	}
	if a, ok := arg.(*ir.AddrExpr); ok && a.Op() == ir.OADDR {
		x, ok := a.X.(*ir.Name)
		return ok && x.Curfn == fn && x.Class == ir.PAUTO && !x.IsClosureVar() && !x.AutoTemp()
	}
	x, ok := arg.(*ir.Name)
	return ok && x.Curfn == fn && (x.Class == ir.PAUTO || x.Class == ir.PPARAM) &&
		!x.IsClosureVar() && !x.AutoTemp() && !x.Addrtaken() && !assigned.Reassigned(x)
}
