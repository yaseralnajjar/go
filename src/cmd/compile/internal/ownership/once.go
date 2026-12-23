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

// An initialization has one lock and one completion bit per source
// declaration. Keep both in the declaring scope. A captured pair must
// pass the same publication, guard and join proofs as an explicit lock.
type initialization struct {
	lock, done *ir.Name
}

// Each generated condition and unlock identifies a publication boundary.
// The mutex pass will independently check lock identity and all exit paths.
type initializationSites map[*ir.IfStmt]*ir.CallExpr

type initializationPlan struct {
	cells    map[*ir.Name]initialization
	consumed map[*ir.Func]bool
	sites    initializationSites
}

func lowerInitializations(pkg *ir.Package) initializationSites {
	p := initializationPlan{cells: make(map[*ir.Name]initialization)}
	for _, x := range pkg.Externs {
		if x.Class == ir.PEXTERN && onceType(x.Type()) && x.Sym().Pkg == types.LocalPkg && !types.IsExported(x.Sym().Name) &&
			x.Sym().Linkname == "" && x.Defn == nil && x.Embed == nil {
			p.declare(pkg, x)
		}
	}
	for _, fn := range pkg.Funcs {
		for _, x := range fn.Dcl {
			if x.Class == ir.PAUTO && !x.IsClosureVar() && x.Curfn == fn && onceType(x.Type()) {
				p.declare(pkg, x)
			}
		}
	}
	if len(p.cells) == 0 {
		return nil
	}
	p.consumed = make(map[*ir.Func]bool)
	p.sites = make(initializationSites)
	for _, fn := range pkg.Funcs {
		ir.WithFunc(fn, func() {
			rewriteStatements(fn, func(stmt ir.Node) ir.Nodes { return p.lower(fn, stmt) })
		})
	}
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool { return p.consumed[fn] })
	remove := func(v *ir.Name) bool { return p.cells[v.Canonical()].lock != nil }
	pkg.Externs = slices.DeleteFunc(pkg.Externs, remove)
	for _, fn := range pkg.Funcs {
		fn.Dcl = slices.DeleteFunc(fn.Dcl, remove)
		fn.ClosureVars = slices.DeleteFunc(fn.ClosureVars, remove)
		ir.DoChildrenWithHidden(fn, remainingOnce)
	}
	return p.sites
}

func remainingOnce(n ir.Node) bool {
	if x, ok := n.(*ir.Name); ok && x.Op() == ir.ONAME && onceType(x.Type()) {
		reject(x, "Once requires a stable private declaration and direct Do calls")
		return true
	}
	return ir.DoChildrenWithHidden(n, remainingOnce)
}

func (p *initializationPlan) declare(pkg *ir.Package, x *ir.Name) {
	if !syncLayout(x.Type()) {
		reject(x, "invalid Once representation")
		return
	}
	id := len(p.cells)
	slot := func(name string, t *types.Type) *ir.Name {
		sym := typecheck.LookupNum(".once"+name, id)
		if x.Class == ir.PAUTO {
			return x.Curfn.NewLocal(x.Pos(), sym, t)
		}
		v := ir.NewNameAt(x.Pos(), sym, t)
		v.Class = ir.PEXTERN
		pkg.Externs = append(pkg.Externs, v)
		return v
	}
	v := initialization{slot("Lock", x.Type().Field(1).Type), slot("Done", types.Types[types.TBOOL])}
	v.lock.SetAddrtaken(true)
	p.cells[x] = v
}

func (p *initializationPlan) lower(fn *ir.Func, stmt ir.Node) ir.Nodes {
	if as, ok := stmt.(*ir.AssignStmt); ok {
		x := syncDecl(fn, as, onceType)
		v, ok := p.cells[x]
		if !ok {
			return nil
		}
		zero := func(slot *ir.Name) ir.Node {
			def := ir.NewAssignStmt(as.Pos(), slot, nil)
			def.PtrInit().Append(ir.NewDecl(as.Pos(), ir.ODCL, slot))
			return typecheck.Stmt(def)
		}
		return ir.Nodes{zero(v.lock), zero(v.done)}
	}
	x, op := syncOperationCall(stmt, onceType)
	if op != ".Do" {
		return nil
	}
	v, ok := p.cells[x.Canonical()]
	if !ok {
		return nil
	}
	call := stmt.(*ir.CallExpr)
	body := initializationBody(fn, call.Args[1], p.consumed)
	if body == nil {
		reject(stmt, "Once.Do requires a synchronous initializer with a checked fallthrough path")
		return nil
	}
	if x.IsClosureVar() {
		v.lock = captureLocal(fn, v.lock)
		v.done = captureLocal(fn, v.done)
	}
	return v.expand(call, body, p.sites)
}

// Move a single-use literal into its synchronous call site. References
// to captures become references to the original bindings, never copies.
// The lock audit below must still prove the entire body fault-free,
// nonblocking and bounded, including all paths through nested branches.
func initializationBody(fn *ir.Func, arg ir.Node, consumed map[*ir.Func]bool) ir.Nodes {
	lit, ok := arg.(*ir.ClosureExpr)
	if !ok || len(lit.Init()) != 0 || lit.Func.ClosureParent != fn || lit.Func.OClosure != lit || consumed[lit.Func] {
		return nil
	}
	f := lit.Func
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
	for _, v := range f.Dcl {
		v.Curfn = fn
		fn.Dcl = append(fn.Dcl, v)
	}
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if v, ok := n.(*ir.Name); ok {
			if v.IsClosureVar() && v.Curfn == f {
				return v.Outer
			}
			return n
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	ir.EditChildrenWithHidden(f, edit)
	consumed[f] = true
	return append(ir.Nodes{}, f.Body...)
}

// A failed try-lock is not proof of publication. Take the lock on every
// path, check completion under it and publish before releasing waiters.
func (v initialization) expand(call *ir.CallExpr, body ir.Nodes, sites initializationSites) ir.Nodes {
	pos := call.Pos()
	method := func(name string) ir.Node {
		addr := typecheck.Expr(ir.NewAddrExpr(pos, v.lock))
		sel := typecheck.NewMethodExpr(pos, addr.Type(), typecheck.Lookup(name))
		return typecheck.Call(pos, sel, ir.Nodes{addr}, false)
	}
	cond := ir.NewUnaryExpr(pos, ir.ONOT, v.done)
	body.Append(ir.NewAssignStmt(pos, v.done, ir.NewBool(pos, true)))
	test := ir.NewIfStmt(pos, cond, body, nil)
	unlock := method("Unlock")
	sites[test] = unlock.(*ir.CallExpr)
	return ir.Nodes{method("Lock"), typecheck.Stmt(test), unlock}
}

// A private value written exclusively by a single Once is immutable
// after Do returns. Take its value under the lock so both mutex audits
// (including the later one on lowered IR) see the synchronization.
// Local values need no snapshot. The join proof separately accounts
// for transfers to and from a worker phase.
func (sites initializationSites) publish(pkg *ir.Package) {
	if len(sites) == 0 {
		return
	}
	writers := make(map[*ir.Name]*ir.Name)
	var visit func(ir.Node, *ir.Name) bool
	visit = func(n ir.Node, lock *ir.Name) bool {
		if test, ok := n.(*ir.IfStmt); ok && sites[test] != nil {
			lock, _ = mutexCall(sites[test])
			if lock != nil && lock.Class != ir.PEXTERN {
				lock = nil
			}
		}
		packageWrites(n, func(x *ir.Name) {
			if prev, seen := writers[x]; seen && prev != lock {
				writers[x] = nil
			} else {
				writers[x] = lock
			}
		})
		return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return visit(child, lock) })
	}
	for _, fn := range pkg.Funcs {
		visit(fn, nil)
	}
	for _, fn := range pkg.Funcs {
		// A jump could bypass the point where the snapshot is taken.
		if ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OGOTO || n.Op() == ir.OLABEL }) {
			continue
		}
		ir.WithFunc(fn, func() {
			ir.Visit(fn, func(n ir.Node) {
				statementLists(n, func(list *ir.Nodes) {
					sites.snapshots(fn, list, writers)
				})
			})
		})
	}
}

// A successful Do dominates the rest of its statement list. Never
// substitute inside another initializer, including its completion test.
func (sites initializationSites) snapshots(fn *ir.Func, list *ir.Nodes, writers map[*ir.Name]*ir.Name) {
	var out ir.Nodes
	start := 0
	type publication struct {
		unlock int
		values map[*ir.Name]*ir.Name
	}
	active := make(map[*ir.Name]publication)
	loads := make(map[int]ir.Nodes)
	for i, n := range *list {
		test, ok := n.(*ir.IfStmt)
		if ok && sites[test] != nil {
			if i+1 < len(*list) && (*list)[i+1] == sites[test] {
				if lock, op := mutexCall(sites[test]); op == "Unlock" && lock.Class == ir.PEXTERN {
					active[lock] = publication{i + 1, make(map[*ir.Name]*ir.Name)}
				}
			}
			continue
		}
		if len(active) == 0 {
			continue
		}
		var edit func(ir.Node) ir.Node
		edit = func(n ir.Node) ir.Node {
			if test, ok := n.(*ir.IfStmt); ok && sites[test] != nil {
				return n
			}
			if x, ok := n.(*ir.Name); ok {
				pub, ok := active[writers[x]]
				if !ok || !guardableValue(x) {
					return n
				}
				if v := pub.values[x]; v != nil {
					return v
				}
				pos := (*list)[pub.unlock].Pos()
				v := fn.NewLocal(pos, typecheck.LookupNum(".published", len(fn.Dcl)), x.Type())
				as := ir.NewAssignStmt(pos, v, x)
				as.Def = true
				v.Defn = as
				as.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, v))
				loads[pub.unlock] = append(loads[pub.unlock], typecheck.Stmt(as))
				pub.values[x] = v
				return v
			}
			ir.EditChildrenWithHidden(n, edit)
			return n
		}
		edit(n)
	}
	if len(loads) == 0 {
		return
	}
	for i := range *list {
		if len(loads[i]) == 0 {
			continue
		}
		out = append(out, (*list)[start:i]...)
		out = append(out, loads[i]...)
		start = i
	}
	*list = append(out, (*list)[start:]...)
}
