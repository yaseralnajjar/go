// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"
	"strings"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A publication has one address for the lifetime of main. Its payload
// never escapes the guard. Each Load makes a private copy at the point
// of the call, even if another worker replaces the value immediately.
type publication struct {
	reader            *versionSlot
	writes            []*ir.CallExpr
	load, store, swap *ir.Func
	first             *ir.CallExpr
	index             int
}

func publicationType(t *types.Type) bool {
	return t != nil && t.IsStruct() && t.Sym() != nil && t.Sym().Pkg.Path == "sync/atomic" &&
		strings.HasPrefix(t.Sym().Name, "Pointer[")
}

func publicationMethod(fn *ir.Func) bool {
	r := fn.Type().Recv()
	return r != nil && r.Type.IsPtr() && publicationType(r.Type.Elem())
}

// The shaped declaration has a hidden dictionary. Only a direct call
// with a static dictionary and the concrete receiver's own T can be
// replaced. A method value or an indirect receiver may alias the cell.
func publicationCall(call *ir.CallExpr) (*ir.Name, string) {
	x, sel := directSyncCall(call)
	if x == nil || !publicationType(x.Type()) || len(call.Init()) != 0 || call.IsDDD ||
		call.DeferAt != nil || call.RType != nil || sel.Selection == nil || sel.Selection.Sym != sel.Sel ||
		len(call.Args) < 2 || !staticDictionaryAddress(call.Args[1]) {
		return nil, ""
	}
	name := ir.MethodExprName(sel)
	if name == nil || name.Func == nil || !publicationMethod(name.Func) || name.Sym().Pkg != x.Type().Sym().Pkg ||
		name.Sym().Linkname != "" || !name.Type().HasShape() || name.Func.Wrapper() || len(name.Func.Body) != 0 {
		return nil, ""
	}
	recv := x.Type()
	if recv.NumFields() != 3 || recv.HasShape() || !mutexType(recv.Field(2).Type) {
		return nil, ""
	}
	tag := recv.Field(0).Type
	if !tag.IsArray() || tag.NumElem() != 0 || !tag.Elem().IsPtr() {
		return nil, ""
	}
	t := tag.Elem()
	switch sel.Sel.Name {
	case "Load":
		if len(call.Args) == 2 && types.Identical(call.Type(), t) {
			return x.Canonical(), "Load"
		}
	case "Store", "Swap":
		if len(call.Args) == 3 && types.Identical(call.Args[2].Type(), t) && (sel.Sel.Name == "Store" || types.Identical(call.Type(), t)) {
			return x.Canonical(), sel.Sel.Name
		}
	}
	return nil, ""
}

func (tasks *taskChecks) lowerPublications(pkg *ir.Package) bool {
	var main *ir.Func
	var needed bool
	for _, fn := range pkg.Funcs {
		if frameMain(fn) {
			main = fn
		}
		if publicationMethod(fn) {
			needed = true
		}
	}
	if !needed {
		return false
	}
	if main == nil || !entryFrame(main) || functionReferences(pkg)[main] != 0 || ir.Any(main, func(n ir.Node) bool { return n.Op() == ir.OGOTO }) {
		base.Errorf("ownership: atomic pointer publication requires a single entry frame")
		return true
	}
	workers := make(workerRoots)
	if !tasks.walkWorkers(main, func(fn *ir.Func, _, _ *ir.RangeStmt, origin workerOrigin) {
		workers[fn] = origin
	}) {
		reject(main, "atomic pointer publication requires a complete worker tree")
		return true
	}
	cells := make(map[*ir.Name]*publication)
	launch := make(map[*ir.GoDeferStmt]int)
	for i, stmt := range main.Body {
		if site, _, _ := tasks.workerRoot(stmt); site != nil {
			launch[site] = i
		}
		call, ok := stmt.(*ir.CallExpr)
		if !ok {
			continue
		}
		x, op := publicationCall(call)
		if op != "Store" || cells[x] != nil {
			continue
		}
		if !(x.Class == ir.PAUTO && x.Curfn == main && !x.AutoTemp() ||
			x.Class == ir.PEXTERN && x.Sym().Pkg == types.LocalPkg && !types.IsExported(x.Sym().Name) &&
				x.Sym().Linkname == "" && x.Defn == nil) {
			continue
		}
		t := x.Type()
		if !packageField(t.Field(0).Type.Elem().Elem()) {
			reject(x, "atomic pointer requires a scalar or small pointer-free snapshot")
			return true
		}
		cells[x] = newPublication(pkg, x, call, i)
	}

	// Check source order in main and use the outermost launch point
	// for every child. No worker can observe the initial nil value.
	plan := publicationPlan{cells: cells, slots: make(versionSlots)}
	// A captured input can be declared in a function visited later.
	for _, fn := range pkg.Funcs {
		plan.slots.locals(fn)
	}
	for _, fn := range pkg.Funcs {
		if publicationMethod(fn) {
			continue
		}
		index := -1
		if site := workers[fn].root; site != nil {
			index = launch[site]
		}
		ir.WithFunc(fn, func() { plan.rewrite(fn, main, index) })
		fn.ClosureVars = slices.DeleteFunc(fn.ClosureVars, func(v *ir.Name) bool { return cells[v.Canonical()] != nil })
	}
	if base.Errors() != 0 {
		return true
	}
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, publicationMethod)
	main.Dcl = slices.DeleteFunc(main.Dcl, func(x *ir.Name) bool { return cells[x] != nil })
	pkg.Externs = slices.DeleteFunc(pkg.Externs, func(x *ir.Name) bool { return cells[x] != nil })
	plan.slots.collect(pkg, main, workers)
	// A snapshot can cross a checked launch by value. A captured
	// binding with another assignment needs a separate guard proof.
	for _, s := range plan.slots {
		if s.shared && s.replaced {
			s.invalid = true
		}
	}
	plan.slots.selectComponents()
	for _, n := range plan.snapshots {
		if plan.slots.lookup(n).group == nil {
			reject(n, "atomic pointer snapshot must be non-nil and read-only and cannot expose pointer identity")
			return true
		}
	}
	// Store and Swap contribute the same set of possible values to
	// every observation. Different cells can meet through a local.
	for _, c := range cells {
		if c.reader != nil {
			g := c.reader.group
			g.writes = append(g.writes, c.writes...)
		}
	}
	plan.slots.apply(pkg, nil)
	return true
}

type publicationPlan struct {
	cells     map[*ir.Name]*publication
	slots     versionSlots
	snapshots []ir.Node
}

func (p *publicationPlan) rewrite(fn, main *ir.Func, index int) {
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if as, ok := n.(*ir.AssignStmt); ok && fn == main && as.Y == nil {
			if x, ok := as.X.(*ir.Name); ok && p.cells[x] != nil && recordDecl(as, x) {
				return typecheck.Stmt(ir.NewBlockStmt(as.Pos(), nil))
			}
		}
		if call, ok := n.(*ir.CallExpr); ok {
			x, op := publicationCall(call)
			if x != nil {
				return p.operation(fn, index, call, x, op, edit)
			}
		}
		if publicationType(n.Type()) || n.Type() != nil && n.Type().IsPtr() && publicationType(n.Type().Elem()) {
			reject(n, "atomic pointer requires a direct Load, Store or Swap on a stable variable")
			return n
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	for i, stmt := range fn.Body {
		if fn == main {
			index = i
		}
		fn.Body[i] = edit(stmt)
	}
}

// Keep each pointer result as a distinct vertex until every alias
// and projection has been checked, including nested exchanges.
func (p *publicationPlan) operation(fn *ir.Func, index int, call *ir.CallExpr, x *ir.Name, op string, edit func(ir.Node) ir.Node) ir.Node {
	c := p.cells[x]
	if c == nil || index <= c.index && c.first != call {
		reject(call, "atomic pointer requires an unconditional Store before any read or worker launch")
		return call
	}
	var args ir.Nodes
	target := c.load
	if op != "Load" {
		var value ir.Node
		src := call.Args[2]
		if fresh := localCell(fn, x, src); fresh != nil {
			if fresh.init == nil {
				value = typecheck.Expr(ir.NewZero(call.Pos(), c.store.Type().Param(0).Type))
			} else {
				value = edit(fresh.init)
			}
		} else {
			// Record a projection, just like an explicit read. The alias
			// proof below must cover every use of the source, including
			// uses after this call. Evaluate it before taking the lock.
			src = edit(src)
			s := p.slots.lookup(src)
			if s == nil {
				reject(call, "atomic pointer publication requires a fresh value or a proven immutable snapshot")
				return call
			}
			s.published = true
			p.snapshots = append(p.snapshots, src)
			value = typecheck.Expr(ir.NewStarExpr(src.Pos(), src))
		}
		args = ir.Nodes{value}
		target = c.store
		if op == "Swap" {
			target = c.swap
		}
	}
	helper := typecheck.Call(call.Pos(), target.Nname, args, false).(*ir.CallExpr)
	if op == "Store" {
		// Keep the statement identity used by the enclosing worker
		// interval. A store has no results in either representation.
		call.Fun, call.Args = helper.Fun, helper.Args
		c.writes = append(c.writes, call)
		return call
	}
	if op == "Swap" {
		c.writes = append(c.writes, helper)
	}
	s := &versionSlot{published: true, initialized: true, storage: helper}
	if c.reader == nil {
		c.reader = s
	} else {
		s.connect(c.reader)
	}
	p.snapshots = append(p.snapshots, call)
	p.slots[call] = s
	return call
}

// Keep the critical section to typed copies. A call evaluates the
// entire Store argument before acquiring the guard, and releases it
// before evaluating any consumer of Load, including on short-circuit
// paths. All helpers pass through the ordinary mutex and exit audits.
func newPublication(pkg *ir.Package, x *ir.Name, first *ir.CallExpr, index int) *publication {
	pos := x.Pos()
	id := len(pkg.Externs)
	t := x.Type().Field(0).Type.Elem().Elem()
	value := ir.NewNameAt(pos, typecheck.LookupNum("ownership.value", id), t)
	guard := ir.NewNameAt(pos, typecheck.LookupNum("ownership.guard", id), x.Type().Field(2).Type)
	value.Class, guard.Class = ir.PEXTERN, ir.PEXTERN
	guard.SetAddrtaken(true)
	pkg.Externs = append(pkg.Externs, value, guard)
	if t.IsArray() {
		pkg.OwnershipSharedStorage.Add(value)
	}
	helper := func(op string) *ir.Func {
		var params, results []*types.Field
		if op != "Load" {
			params = []*types.Field{types.NewField(pos, typecheck.Lookup("next"), t)}
		}
		if op != "Store" {
			results = []*types.Field{types.NewField(pos, typecheck.Lookup("old"), t)}
		}
		fn := ir.NewFunc(pos, pos, typecheck.LookupNum("ownership."+op, id), types.NewSignature(nil, params, results))
		typecheck.DeclFunc(fn)
		defer typecheck.FinishFuncBody()
		method := func(name string) ir.Node {
			addr := typecheck.Expr(ir.NewAddrExpr(pos, guard))
			sel := typecheck.NewMethodExpr(pos, addr.Type(), typecheck.Lookup(name))
			return typecheck.Call(pos, sel, ir.Nodes{addr}, false)
		}
		fn.Body.Append(method("Lock"))
		var old *ir.Name
		if len(results) != 0 {
			old = fn.Dcl[len(params)]
			fn.Body.Append(typecheck.Stmt(ir.NewAssignStmt(pos, old, value)))
		}
		if len(params) != 0 {
			fn.Body.Append(typecheck.Stmt(ir.NewAssignStmt(pos, value, fn.Dcl[0])))
		}
		fn.Body.Append(method("Unlock"))
		if old != nil {
			fn.Body.Append(typecheck.Stmt(ir.NewReturnStmt(pos, ir.Nodes{old})))
		}
		return fn
	}
	return &publication{load: helper("Load"), store: helper("Store"), swap: helper("Swap"), first: first, index: index}
}
