// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/staticinit"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A signature requests a body. Only the literal and its exact static
// interface conversion establish the dynamic type of the result.
func interfaceFactorySignature(fn *ir.Func) bool {
	sig := fn.Type()
	if sig.Recv() != nil || sig.IsVariadic() || sig.HasShape() || sig.NumResults() != 1 || sig.Result(0).Sym != nil || !interfaceParameterType(sig.Result(0).Type) ||
		fn.Sym().Linkname != "" || ir.IsIntrinsicSym(fn.Sym()) || fn.Pragma&^ir.Noinline != 0 || !interfaceInputs(sig) {
		return false
	}
	for _, f := range sig.Params() {
		if !scalar(f.Type) && !interfaceParameterType(f.Type) {
			return false
		}
	}
	return true
}

func interfaceFactory(fn *ir.Func) *ir.AddrExpr {
	if !interfaceFactorySignature(fn) || !concreteBody(fn) || len(fn.Body) != 1 {
		return nil
	}
	ret, ok := fn.Body[0].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 {
		return nil
	}
	box, ok := ret.Results[0].(*ir.ConvExpr)
	if !ok || box.Op() != ir.OCONVIFACE || len(box.Init()) != 0 || box.ElemRType != nil || box.ElemElemRType != nil || !types.IdenticalStrict(box.Type(), fn.Type().Result(0).Type) {
		return nil
	}
	addr, ok := box.X.(*ir.AddrExpr)
	if !ok || addr.Op() != ir.OPTRLIT || !recordReceiver(addr.Type()) || checkedInterfaceOperand(box, addr.Type(), box.Type()) != addr {
		return nil
	}
	return checkedTree(fn, addr)
}

// An unaliased constructor passed directly to a private helper can
// build its record in the helper's frame. Pass all original operands at
// the original call site. The body must be a pure record literal and
// every call must have the same constructor in this argument position.
func (d *dispatchRecords) placeFactoryInputs(pkg *ir.Package, trees map[*ir.Func]*construction) {
	calls := make(map[*ir.Func][]*ir.CallExpr)
	for _, fn := range pkg.Funcs {
		if LocalInterfaceTemplate(fn) && (types.LocalPkg.Name == "main" || pkg.OwnershipInstances[fn]) {
			calls[fn] = nil
		}
	}
	if len(calls) == 0 {
		return
	}
	seen := make(map[*ir.CallExpr]bool)
	for _, fn := range pkg.Funcs {
		ir.WithFunc(fn, func() { forwardFactoryInputs(fn, trees, calls) })
		var w nodeWalk
		w.visit = func(n ir.Node) bool {
			if x, ok := n.(*ir.Name); ok && x.Class == ir.PFUNC {
				if sites, found := calls[x.Func]; found {
					call := directRecordCall(w.parent, x.Func)
					_, delayed := w.grand.(*ir.GoDeferStmt)
					if call == nil || delayed || call.Fun != x || seen[call] {
						delete(calls, x.Func)
					} else {
						seen[call] = true
						calls[x.Func] = append(sites, call)
					}
				}
			}
			return w.children(n)
		}
		w.visit(fn)
	}
	// Replace from right to left so each remaining slot keeps its index.
	for _, fn := range pkg.Funcs {
		sites := calls[fn]
		if len(sites) == 0 {
			continue
		}
		for i := fn.Type().NumParams() - 1; i >= 0; i-- {
			arg := sites[0].Args[i]
			factory := directTarget(arg)
			tree := trees[factory]
			if tree == nil || !interfaceFactorySignature(factory) || !types.IdenticalStrict(fn.Type().Param(i).Type, arg.Type()) ||
				recordInitializer(tree.literal.X, tree.literal.Type(), factory.Type().Params()) == nil {
				continue
			}
			if slices.ContainsFunc(sites, func(call *ir.CallExpr) bool { return !movableFactory(call, i, factory) }) {
				continue
			}
			ir.WithFunc(fn, func() {
				if placeFactoryInput(fn, i, factory, sites) {
					if d.placed == nil {
						d.placed = make(map[*ir.Func]bool)
					}
					d.placed[fn] = true
				}
			})
		}
	}
}

// A local name used once as an argument can be treated like the
// corresponding nested call. Keep the evaluation point by requiring
// adjacent full statements and no preceding argument effects. Account
// for closure captures and compiler-generated references as well.
func forwardFactoryInputs(fn *ir.Func, trees map[*ir.Func]*construction, consumers map[*ir.Func][]*ir.CallExpr) {
	var inputs map[*ir.Name]*ir.CallExpr
	ir.Visit(fn, func(n ir.Node) {
		statementLists(n, func(list *ir.Nodes) {
			for i, stmt := range *list {
				as, ok := stmt.(*ir.AssignStmt)
				if !ok || i+1 == len(*list) {
					continue
				}
				target := directTarget(as.Y)
				if trees[target] == nil || !interfaceFactorySignature(target) {
					continue
				}
				factory := constructorCall(fn, as, target, -1)
				if factory == nil {
					continue
				}
				call := cancellableCall(fn, (*list)[i+1])
				if call == nil {
					continue
				}
				if _, ok := consumers[directTarget(call)]; !ok {
					continue
				}
				for _, arg := range call.Args {
					if arg == as.X {
						if inputs == nil {
							inputs = make(map[*ir.Name]*ir.CallExpr)
						}
						inputs[arg.(*ir.Name)] = call
						break
					}
					if !stableRecordInput(arg) || staticinit.AnySideEffects(arg) {
						break
					}
				}
			}
		})
	})
	if len(inputs) == 0 {
		return
	}
	var used ir.NameSet
	var w nodeWalk
	w.visit = func(n ir.Node) bool {
		switch x := n.(type) {
		case *ir.ClosureExpr:
			for _, v := range x.Func.ClosureVars {
				delete(inputs, v.Canonical())
			}
		case *ir.Name:
			call := inputs[x]
			if call == nil || w.parent == x.Defn || w.parent.Op() == ir.ODCL && w.grand == x.Defn {
				return false
			}
			if w.parent != call || used.Has(x) {
				delete(inputs, x)
			} else {
				used.Add(x)
			}
			return false
		}
		return w.children(n)
	}
	w.visit(fn)
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		if as, ok := stmt.(*ir.AssignStmt); ok {
			if x, ok := as.X.(*ir.Name); ok && inputs[x] != nil && used.Has(x) && x.Defn == as {
				call := inputs[x]
				call.Args[slices.Index(call.Args, ir.Node(x))] = as.Y
				return ir.Nodes{typecheck.Stmt(ir.NewBlockStmt(as.Pos(), nil))}
			}
		}
		return nil
	})
	fn.Dcl = slices.DeleteFunc(fn.Dcl, func(x *ir.Name) bool { return inputs[x] != nil && used.Has(x) })
}

// Removing the inner call removes an evaluation boundary. In particular,
// a later call might change a variable read by the constructor. Require
// those reads to be stable across all subsequent side effects.
func movableFactory(call *ir.CallExpr, i int, factory *ir.Func) bool {
	inner := directRecordCall(call.Args[i], factory)
	if inner == nil {
		return false
	}
	later := slices.ContainsFunc(call.Args[i+1:], staticinit.AnySideEffects)
	return canSnapshotBefore(factory.Type().Params(), inner.Args, false, later)
}

func placeFactoryInput(fn *ir.Func, i int, factory *ir.Func, calls []*ir.CallExpr) bool {
	sig := fn.Type()
	p, ok := sig.Param(i).Nname.(*ir.Name)
	if !ok || p == nil || p.Class != ir.PPARAM || p.Curfn != fn || p.Addrtaken() || p.IsClosureVar() || i >= len(fn.Dcl) || fn.Dcl[i] != p || ir.Reassigned(p) {
		return false
	}
	var fields []*types.Field
	var names []*ir.Name
	var args ir.Nodes
	for j, f := range factory.Type().Params() {
		x := ir.NewNameAt(p.Pos(), typecheck.LookupNum(".input", len(fn.Dcl)+j), f.Type)
		x.Class, x.Curfn = ir.PPARAM, fn
		field := types.NewField(x.Pos(), x.Sym(), x.Type())
		field.Nname = x
		fields = append(fields, field)
		names = append(names, x)
		args = append(args, x)
	}
	fn.Dcl = append(slices.Replace(fn.Dcl, i, i+1, names...), p)
	params := sig.Params()
	fn.Nname.SetType(types.NewSignature(nil, slices.Concat(params[:i], fields, params[i+1:]), sig.Results()))
	p.Class = ir.PAUTO
	inner := ir.Copy(calls[0].Args[i]).(*ir.CallExpr)
	inner.Args = args
	as := ir.NewAssignStmt(p.Pos(), p, inner)
	as.Def = true
	p.Defn = as
	as.PtrInit().Append(ir.NewDecl(p.Pos(), ir.ODCL, p))
	fn.Body = append(ir.Nodes{typecheck.Stmt(as)}, fn.Body...)
	for _, call := range calls {
		nested := call.Args[i].(*ir.CallExpr)
		call.Args = slices.Replace(call.Args, i, i+1, nested.Args...)
		if sig.NumResults() > 1 {
			call.SetType(fn.Type().ResultsTuple())
		}
	}
	return true
}

// Resolve uses before splitting the record. Never change an interface
// binding whose representation can be observed outside its method calls.
func resolveFactoryResults(pkg *ir.Package, fn *ir.Func, roots map[*ir.Name]*types.Type, methods map[*ir.Func]*ir.Func, read func(*ir.Package, *ir.Func) *ir.Func) {
	var calls []*ir.CallExpr
	var walk nodeWalk
	walk.visit = func(n ir.Node) bool {
		switch v := n.(type) {
		case *ir.ClosureExpr:
			for _, x := range v.Func.ClosureVars {
				if roots[x.Canonical()] != nil {
					reject(v, "cannot capture an interface constructor result")
					return true
				}
			}
		case *ir.Name:
			if roots[v] == nil || walk.parent == v.Defn || walk.parent.Op() == ir.ODCL && walk.grand == v.Defn {
				return false
			}
			call := receiverCall(v, walk.parent, walk.grand)
			if call == nil || walk.outer != nil && (walk.outer.Op() == ir.OGO || walk.outer.Op() == ir.ODEFER) {
				reject(v, "interface constructor requires a synchronous local receiver")
				return true
			}
			calls = append(calls, call)
		}
		return walk.children(n)
	}
	if walk.visit(fn) {
		return
	}
	for x, t := range roots {
		x.SetType(t)
	}
	for _, call := range calls {
		sel := call.Fun.(*ir.SelectorExpr)
		x := sel.X.(*ir.Name)
		var method *ir.Func
		for _, m := range x.Type().Elem().Methods() {
			if m.Sym == sel.Selection.Sym {
				if name, ok := m.Nname.(*ir.Name); ok && name != nil {
					method = name.Func
				}
				break
			}
		}
		if method == nil || method.Type().Recv() == nil || !types.IdenticalStrict(method.Type().Recv().Type, x.Type()) {
			reject(call, "interface result requires a direct concrete method")
			return
		}
		local := interfaceLocal{slots: []*ir.Name{x}}
		local.call(call, sel, nil)
		if !pkg.OwnershipTemplates[method] {
			continue
		}
		if !recordAccessMethod(method) {
			reject(call, "cannot project the concrete receiver method")
			return
		}
		if methods[method] == nil {
			methods[method] = read(pkg, method)
		}
		if methods[method] == nil {
			reject(call, "missing receiver method body")
			return
		}
		bindLocalCall(call, methods[method])
	}
}
