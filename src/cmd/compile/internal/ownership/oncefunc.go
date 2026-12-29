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

// A OnceFunc binding is a pair of a guard and an action, not a new
// guard at each invocation. Keep the identity of the declaration across
// closure captures. The ordinary critical-section audits must prove the
// action always completes. In particular there's no panic to replay.
type boundInitialization struct {
	def    *ir.AssignStmt
	root   *ir.Name
	action *ir.Func
}

func onceFactory(fn *ir.Func) bool {
	if fn == nil || fn.Sym().Name != "OnceFunc" || fn.Sym().Pkg == nil || fn.Sym().Pkg.Path != "sync" || fn.Sym().Linkname != "" || fn.Wrapper() || fn.ABIWrapper() {
		return false
	}
	sig := fn.Type()
	action := types.NewSignature(nil, nil, nil)
	return sig.Recv() == nil && !sig.HasShape() && !sig.IsVariadic() &&
		sig.NumParams() == 1 && types.Identical(sig.Param(0).Type, action) &&
		sig.NumResults() == 1 && types.Identical(sig.Result(0).Type, action)
}

// A package initializer may run user code before later variables are
// assigned. Only fold factories in the initial effect-free prefix.
// Local cells instead start at each execution of their declaration.
func (p *initializationPlan) bind(pkg *ir.Package, fn *ir.Func) {
	if fn.IsPackageInit() {
		for _, n := range fn.Body {
			as, ok := n.(*ir.AssignStmt)
			if !ok || len(as.Init()) != 0 || as.Y == nil {
				break
			}
			if !p.bindAction(pkg, fn, as) && !inertValue(as.Y, nil) {
				break
			}
		}
		return
	}
	visitStatements(fn, func(n ir.Node) {
		if as, ok := n.(*ir.AssignStmt); ok {
			p.bindAction(pkg, fn, as)
		}
	})
}

// Remove alias declarations only after recording their original cell.
// The final walk over the rewritten IR rejects every remaining use,
// including reassignment, address taking and escape through a call.
func (p *initializationPlan) prepare(pkg *ir.Package, fn *ir.Func) {
	ir.Visit(fn, func(n ir.Node) {
		statementLists(n, func(list *ir.Nodes) {
			*list = slices.DeleteFunc(*list, func(stmt ir.Node) bool {
				as, ok := stmt.(*ir.AssignStmt)
				if !ok {
					return false
				}
				x, _ := as.X.(*ir.Name)
				b := p.bound[x]
				return b.def == as && (x != b.root || x.Class == ir.PEXTERN)
			})
		})
	})
	// Present the same literal to the worker and join analyses as an
	// explicit wg.Go(func() { f() }). The worker captures the original
	// guard and action environment when the call is expanded.
	visitStatements(fn, func(n ir.Node) {
		if _, op := waitCall(n); op != ".Go" {
			return
		}
		call := n.(*ir.CallExpr)
		x, ok := call.Args[1].(*ir.Name)
		if !ok || p.bound[x.Canonical()].root == nil {
			return
		}
		call.Args[1] = groupCall(pkg, fn, x).OClosure
	})
}

func (p *initializationPlan) bindAction(pkg *ir.Package, fn *ir.Func, as *ir.AssignStmt) bool {
	if as.Y == nil || len(as.Y.Init()) != 0 {
		return false
	}
	x, ok := as.X.(*ir.Name)
	if !ok || x.Defn != as || x.Addrtaken() || x.AutoTemp() || ir.IsBlank(x) || x.Sym().Linkname != "" ||
		x.Type().Kind() != types.TFUNC || !types.Identical(x.Type(), as.Y.Type()) {
		return false
	}
	if fn.IsPackageInit() {
		if x.Class != ir.PEXTERN || x.Sym().Pkg != types.LocalPkg || types.IsExported(x.Sym().Name) || x.Embed != nil || pkg.OwnershipGenericGlobals[x.Sym().Name] {
			return false
		}
	} else {
		if x.Class != ir.PAUTO || x.Curfn != fn || x.IsClosureVar() || len(as.Init()) != 1 {
			return false
		}
		if d, ok := as.Init()[0].(*ir.Decl); !ok || d.Op() != ir.ODCL || d.X != x {
			return false
		}
	}
	if y, ok := as.Y.(*ir.Name); ok {
		b, ok := p.bound[y.Canonical()]
		if ok {
			b.def = as
			p.bound[x] = b
		}
		return ok
	}
	call, ok := as.Y.(*ir.CallExpr)
	if !ok || !onceFactory(directTarget(call)) || !synchronousCallback(call, nil) {
		return false
	}
	t, ok := types.PkgMap()["sync"].Lookup("Once").Def.(*ir.Name)
	if !ok || t.Op() != ir.OTYPE || !onceType(t.Type()) || !syncLayout(t.Type()) {
		return false
	}
	action := p.action(fn, call.Args[0])
	if action == nil {
		return false
	}
	p.allocate(pkg, x, t.Type().Field(1).Type)
	p.bound[x] = boundInitialization{as, x, action}
	return true
}

// Extract a synchronous, single-entry action. Never move a return,
// deferred operation or nested environment into the calling frame.
func (p *initializationPlan) action(fn *ir.Func, arg ir.Node) *ir.Func {
	var f *ir.Func
	switch x := arg.(type) {
	case *ir.ClosureExpr:
		if len(x.Init()) != 0 || x.Prealloc != nil || x.Func.ClosureParent != fn || x.Func.OClosure != x || p.consumed[x.Func] {
			return nil
		}
		f = x.Func
	case *ir.Name:
		if !directFunction(x) || !concreteBody(x.Func) || !privateAction(x.Func) || frameMain(x.Func) {
			return nil
		}
		f = x.Func
	default:
		return nil
	}
	if f.Type().NumParams() != 0 || f.Type().NumResults() != 0 || f.Pragma != 0 || ir.Any(f, func(n ir.Node) bool {
		switch n.Op() {
		case ir.OCLOSURE, ir.ORETURN, ir.ODEFER, ir.OGO, ir.OGOTO, ir.OLABEL:
			return true
		}
		return false
	}) {
		return nil
	}
	for _, v := range f.Dcl {
		if v.Class != ir.PAUTO || v.Curfn != f {
			return nil
		}
	}
	if f.OClosure != nil {
		p.consumed[f] = true
	} else {
		p.helpers[f] = true
	}
	return f
}

// Retain ordinary calls, exported function bindings and references from
// generic bodies, which may only become calls in a later importer.
// The ordinary checker still audits every retained body outside a guard.
func (p *initializationPlan) retireHelpers(pkg *ir.Package) {
	if len(p.helpers) == 0 {
		return
	}
	refs := functionReferences(pkg)
	for _, target := range pkg.OwnershipStaticFuncs {
		refs[target.Func]++
	}
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool {
		return p.helpers[fn] && refs[fn] == 0 && !base.Flag.Cfg.OwnershipRoots[fn.Sym().Name]
	})
}

// Each call site needs fresh temporaries and definitions. References
// into the declaring frame still denote the original variables, even
// for a caller nested within a worker literal.
func instantiateAction(fn, action *ir.Func) ir.Nodes {
	copies := make(map[ir.Node]ir.Node)
	for _, v := range action.ClosureVars {
		copies[v] = captureLocal(fn, v.Canonical())
	}
	return copyFrameBody(fn, action, copies)
}

// Copy the checked body, keeping the identity of shared nodes and
// reconnecting each declaration to the corresponding copied statement.
// The caller supplies the bindings for all parameters and captures.
func copyFrameBody(fn, action *ir.Func, copies map[ir.Node]ir.Node) ir.Nodes {
	return copyFrameList(fn, action.Dcl, action.Body, copies)
}

func copyFrameList(fn *ir.Func, dcl []*ir.Name, list ir.Nodes, copies map[ir.Node]ir.Node) ir.Nodes {
	for _, v := range dcl {
		if v.Class != ir.PAUTO {
			continue
		}
		local := fn.NewLocal(v.Pos(), v.Sym(), v.Type())
		local.SetAddrtaken(v.Addrtaken())
		local.SetAutoTemp(v.AutoTemp())
		copies[v] = local
	}
	var copyNode func(ir.Node) ir.Node
	copyNode = func(n ir.Node) ir.Node {
		if x := copies[n]; x != nil {
			return x
		}
		switch n.Op() {
		case ir.ONAME, ir.ONONAME, ir.OTYPE, ir.OLITERAL, ir.ONIL:
			return n
		}
		x := ir.Copy(n)
		copies[n] = x
		ir.EditChildrenWithHidden(x, copyNode)
		return x
	}
	body := make(ir.Nodes, len(list))
	for i, n := range list {
		body[i] = copyNode(n)
	}
	for _, v := range dcl {
		if v.Class == ir.PAUTO {
			copies[v].(*ir.Name).Defn = copies[v.Defn]
		}
	}
	return body
}
