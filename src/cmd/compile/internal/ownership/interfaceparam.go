// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A private specialization has a closed set of callers. A parameter
// can use one typed slot when all calls supply the same concrete type.
// Forwarding adds an edge between slots. A cycle cannot establish a type.
type interfaceParam struct {
	name     *ir.Name
	concrete *types.Type
	forwards []*interfaceParam
	methods  []*ir.CallExpr
}

type interfaceEntry struct {
	params []*interfaceParam // indexed by argument position, nil for ordinary arguments
	calls  []*ir.CallExpr
}

type interfacePlan struct {
	origins   receiverOrigins
	guards    map[*ir.Func][]*interfaceGuard
	templates map[*ir.Func]bool // signatures only, while exporting source bodies
	entries   map[*ir.Func]*interfaceEntry
	formals   map[*ir.Name]*interfaceParam
	params    []*interfaceParam
}

func lowerInterfaceParams(pkg *ir.Package, receivers *syncMethods) map[*ir.Name]bool {
	main := base.Ctxt.Pkgpath == "main"
	if !main && len(pkg.OwnershipInstances) == 0 {
		return nil
	}
	// An unreachable private helper has no concrete receiver to
	// infer. Include pending optional calls in the reachability walk.
	discardUnreferenced(pkg, func(fn *ir.Func) bool {
		return (main || pkg.OwnershipInstances[fn]) && LocalInterfaceTemplate(fn) &&
			!ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OCLOSURE })
	})
	plan := interfacePlan{origins: make(receiverOrigins), entries: make(map[*ir.Func]*interfaceEntry), formals: make(map[*ir.Name]*interfaceParam)}
	for _, fn := range pkg.Funcs {
		if !main && !pkg.OwnershipInstances[fn] {
			continue
		}
		sig := fn.Type()
		if !concreteBody(fn) || sig.IsVariadic() || fn.Sym().Linkname != "" || types.IsExported(fn.Sym().Name) || ir.IsIntrinsicSym(fn.Sym()) || !interfaceResults(sig) {
			continue
		}
		for i, f := range sig.Params() {
			t := f.Type
			if !templateParameter(t) {
				continue
			}
			x, ok := f.Nname.(*ir.Name)
			if !ok || x == nil || ir.IsBlank(x) || x.Class != ir.PPARAM || x.Curfn != fn || x.Addrtaken() || x.Type() != t {
				continue
			}
			p := &interfaceParam{name: x}
			if plan.entries[fn] == nil {
				plan.entries[fn] = &interfaceEntry{params: make([]*interfaceParam, sig.NumParams())}
			}
			plan.entries[fn].params[i] = p
			plan.formals[x] = p
			plan.params = append(plan.params, p)
		}
	}
	if len(plan.params) == 0 {
		return nil
	}
	for _, fn := range pkg.Funcs {
		plan.findGuards(fn)
		for _, g := range plan.guards[fn] {
			if instance := pkg.OwnershipMethodCalls[g.call]; instance != nil {
				entry := plan.entries[instance]
				src := plan.formals[g.forward]
				if src == nil || entry == nil || len(entry.params) != 2 || entry.params[1] == nil ||
					!types.Identical(src.name.Type(), entry.params[1].name.Type()) {
					reject(g.call, "inconsistent method template argument")
					return nil
				}
				src.forwards = append(src.forwards, entry.params[1])
			}
		}
		for _, stmt := range fn.Body {
			if plan.invalid(stmt, nil, nil) {
				return nil
			}
		}
	}
	if p := resolveInterfaceParams(plan.params); p != nil {
		reject(p.name, "cannot infer one concrete receiver for interface parameter")
		return nil
	}
	for _, fn := range pkg.Funcs {
		if !plan.selectGuards(fn) {
			return nil
		}
	}
	for _, fn := range pkg.Funcs {
		if e := plan.entries[fn]; e != nil {
			ir.WithFunc(fn, func() {
				e.apply(fn)
				plan.selectTypeTests(fn)
			})
		}
	}
	for _, p := range plan.params {
		if receivers.loanType(p.concrete) {
			receivers.inputs.Add(p.name)
			receivers.used.Add(p.name)
		}
	}
	return plan.bufferParams(pkg)
}

// A projected method can forward into a private instance that already
// has a body in the consumer. Check its calls like other templates here.
// The parameter pass must still establish every concrete
// argument on the expanded calls before giving it a calling convention.
func (plan *interfacePlan) forwarding(fn *ir.Func) bool {
	return fn != nil && (plan.entries[fn] != nil || plan.templates[fn] ||
		plan.templates != nil && LocalInterfaceTemplate(fn))
}

// Check all uses, including hidden operands, before editing the first
// signature. No alias of a function or a receiver can retain its old type.
func (plan *interfacePlan) invalid(n, parent, grand ir.Node) bool {
	switch x := n.(type) {
	case *ir.AssignListStmt:
		// A checked assertion declaration contains only four declarations,
		// the parameter read, and copies of the two internal temporaries.
		if plan.formals[assertionSource(x)] != nil {
			return false
		}
	case *ir.Name:
		if x.Class == ir.PFUNC && plan.forwarding(x.Func) {
			if directTarget(parent) != x.Func || x.Func.Nname != x || parent.(*ir.CallExpr).Fun != x {
				reject(x, "interface parameter requires only direct calls")
				return true
			}
		}
		if p := plan.formals[x]; p != nil {
			if guard, ok := parent.(*ir.TypeSwitchGuard); ok && guard.X == x {
				if sw, ok := grand.(*ir.SwitchStmt); ok && sw.Tag == guard && len(sw.Compiled) == 0 {
					return false
				}
			}
			for _, g := range plan.guards[x.Curfn] {
				if parent == g.test || parent == g.call && x == g.forward {
					return false
				}
			}
			// The intrinsic reads the concrete parameter by value. Its
			// index and tag operands cannot contain interface arguments.
			if call, ok := parent.(*ir.CallExpr); ok && (fieldIntrinsic(directTarget(call)) || reflectionIntrinsic(directTarget(call))) && len(call.Args) > 0 && call.Args[0] == x {
				return false
			}
			// A checked record transfer projects the store onto a private
			// caller slot. The concrete interface is still checked there.
			if as, ok := parent.(*ir.AssignStmt); ok && as.Y == x && as.X.Op() == ir.ODOTPTR && plan.templates[x.Curfn] && recordAccessBody(x.Curfn) {
				return false
			}
			// Argument positions are checked at the enclosing call.
			if plan.forwarding(directTarget(parent)) {
				return false
			}
			call := receiverCall(x, parent, grand)
			if call == nil {
				reject(x, "interface parameter requires an immediate method call or forwarding argument")
				return true
			}
			p.methods = append(p.methods, call)
		}
	case *ir.ClosureExpr:
		for _, v := range x.Func.ClosureVars {
			name := v.Canonical()
			if guard, ok := name.Defn.(*ir.TypeSwitchGuard); ok {
				if src, ok := guard.X.(*ir.Name); ok && plan.formals[src] != nil {
					reject(x, "cannot capture a type switch binding")
					return true
				}
			}
			if plan.formals[name] != nil {
				reject(x, "cannot capture an interface parameter")
				return true
			}
		}
	case *ir.CallExpr:
		fn := directTarget(x)
		e := plan.entries[fn]
		if (plan.forwarding(fn) || fieldIntrinsic(fn) || reflectionIntrinsic(fn)) && !interfaceCall(x, parent, fn.Type().NumParams()) {
			return true
		}
		if e != nil && !e.collect(x, plan) {
			return true
		}
	}
	return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return plan.invalid(child, n, parent) })
}

func receiverCall(x *ir.Name, parent, grand ir.Node) *ir.CallExpr {
	sel, ok := parent.(*ir.SelectorExpr)
	call, direct := grand.(*ir.CallExpr)
	if !ok || sel.Op() != ir.ODOTINTER || sel.X != x || sel.Selection == nil || len(sel.Init()) != 0 || !direct || call.Op() != ir.OCALLINTER || call.Fun != sel || call.GoDefer || call.DeferAt != nil || len(call.KeepAlive) != 0 {
		return nil
	}
	return call
}

func interfaceCall(call *ir.CallExpr, parent ir.Node, arity int) bool {
	// An unnormalized defer can still have GoDefer clear. The deferred
	// call saves its operands, even when its ordinary result is empty.
	delayed, _ := parent.(*ir.GoDeferStmt)
	if delayed != nil && delayed.Call == call || call.GoDefer || call.IsDDD != call.Fun.Type().IsVariadic() || call.DeferAt != nil || call.RType != nil || len(call.KeepAlive) != 0 || len(call.Args) != arity {
		reject(call, "interface arguments require a direct synchronous call")
		return false
	}
	return true
}

func (e *interfaceEntry) collect(call *ir.CallExpr, plan *interfacePlan) bool {
	for i, a := range call.Args {
		x, _ := a.(*ir.Name)
		dst := e.params[i]
		if source := plan.formals[x]; source != nil {
			if dst == nil || !types.Identical(x.Type(), dst.name.Type()) {
				reject(call, "cannot forward interface to an unchecked formal")
				return false
			}
			source.forwards = append(source.forwards, dst)
		} else if dst != nil {
			var t *types.Type
			if x != nil && x.Class == ir.PAUTO && types.Identical(x.Type(), dst.name.Type()) {
				t = plan.origins.lookup(x)
			} else if arg := concreteArgument(a, dst.name.Type(), true); arg != nil {
				t = arg.Type()
			}
			if t == nil || dst.concrete != nil && !types.Identical(dst.concrete, t) {
				reject(a, "interface parameter requires one verified concrete type")
				return false
			}
			dst.concrete = t
		}
	}
	e.calls = append(e.calls, call)
	return true
}

// Propagate each known type once. Return a conflicting or unbound
// parameter, or nil if the entire forwarding graph is determined.
func resolveInterfaceParams(params []*interfaceParam) *interfaceParam {
	var work []*interfaceParam
	for _, p := range params {
		if p.concrete != nil {
			work = append(work, p)
		}
	}
	for len(work) > 0 {
		p := work[0]
		work = work[1:]
		for _, dst := range p.forwards {
			if dst.concrete == nil {
				dst.concrete = p.concrete
				work = append(work, dst)
			} else if !types.Identical(dst.concrete, p.concrete) {
				return dst
			}
		}
	}
	for _, p := range params {
		if p.concrete == nil {
			return p
		}
	}
	return nil
}

// Keep the parameter name and its position. The ordinary ownership
// checker sees the real pointer or value and the concrete method body.
func (e *interfaceEntry) apply(fn *ir.Func) {
	sig := fn.Type()
	fields := slices.Clone(sig.Params())
	for i, p := range e.params {
		if p == nil {
			continue
		}
		for _, call := range e.calls {
			if conv, ok := call.Args[i].(*ir.ConvExpr); ok {
				call.Args[i] = conv.X
			} else if v := singletonValue(call.Args[i]); v != nil {
				call.Args[i] = v
			}
		}
		p.name.SetType(p.concrete)
		f := types.NewField(p.name.Pos(), p.name.Sym(), p.concrete)
		f.Nname = p.name
		fields[i] = f
		v := interfaceLocal{slots: []*ir.Name{p.name}}
		for _, call := range p.methods {
			v.call(call, call.Fun.(*ir.SelectorExpr), nil)
		}
	}
	fn.Pragma |= ir.Noinline
	fn.Nname.SetType(types.NewSignature(nil, fields, sig.Results()))
	if sig.NumResults() > 1 {
		for _, call := range e.calls {
			call.SetType(fn.Type().ResultsTuple())
		}
	}
}

func interfaceParameterType(t *types.Type) bool {
	return t.IsInterface() && t != types.ErrorType && (localInterfaceType(t, false) || localInterfaceType(t, true))
}

// An empty interface may be specialized even without a method set.
func templateParameter(t *types.Type) bool {
	return t.IsEmptyInterface() || interfaceParameterType(t)
}
