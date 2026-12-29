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
	operations    []*ir.CallExpr
	payload, lock *types.Type
	guardedPublication
	identity versionIdentity
	first    *ir.CallExpr
	index    int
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
	case "CompareAndSwap":
		if len(call.Args) == 4 && types.Identical(call.Args[2].Type(), t) && types.Identical(call.Args[3].Type(), t) && call.Type() == types.Types[types.TBOOL] {
			return x.Canonical(), sel.Sel.Name
		}
	case "Store", "Swap":
		if len(call.Args) == 3 && types.Identical(call.Args[2].Type(), t) && (sel.Sel.Name == "Store" || types.Identical(call.Type(), t)) {
			return x.Canonical(), sel.Sel.Name
		}
	}
	return nil, ""
}

// pointerValues records the concrete type proved for each unboxed
// atomic.Value operation. The two APIs share one version graph. A
// snapshot can move between cells without acquiring a new identity.
type pointerValues map[*ir.CallExpr]*types.Type

func (values pointerValues) access(call *ir.CallExpr) (x *ir.Name, method string, args ir.Nodes) {
	if values[call] != nil {
		x, method = valueCall(call)
		return x, method, call.Args[1:]
	}
	if x, method = publicationCall(call); x != nil {
		return x, method, call.Args[2:]
	}
	return nil, "", nil
}

func (tasks *taskChecks) lowerPublications(pkg *ir.Package, values pointerValues) bool {
	var main *ir.Func
	needed := len(values) != 0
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
	var order []*ir.Name
	cells := make(map[*ir.Name]*publication)
	launch := make(map[*ir.GoDeferStmt]int)
	for i, w := range tasks.workerStarts(main.Body) {
		launch[w.site] = i
	}
	for i, stmt := range main.Body {
		call, ok := stmt.(*ir.CallExpr)
		if !ok {
			continue
		}
		x, op, _ := values.access(call)
		if op != "Store" || cells[x] != nil {
			continue
		}
		if !(x.Class == ir.PAUTO && x.Curfn == main && !x.AutoTemp() ||
			x.Class == ir.PEXTERN && x.Sym().Pkg == types.LocalPkg && !types.IsExported(x.Sym().Name) &&
				x.Sym().Linkname == "" && x.Defn == nil) {
			continue
		}
		t := x.Type()
		var payload, lock *types.Type
		if ptr := values[call]; ptr != nil {
			payload, lock = ptr.Elem(), t.Field(1).Type
		} else {
			payload, lock = t.Field(0).Type.Elem().Elem(), t.Field(2).Type
		}
		if !packageField(payload) {
			reject(x, "atomic pointer requires a scalar or small pointer-free snapshot")
			return true
		}
		order = append(order, x)
		cells[x] = &publication{first: call, index: i, payload: payload, lock: lock}
	}

	// Check source order in main and use the outermost launch point
	// for every child. No worker can observe the initial nil value.
	plan := publicationPlan{values: values, cells: cells, slots: make(versionSlots), ops: make(map[*ir.CallExpr]*publicationOp)}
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
		ir.WithFunc(fn, func() { plan.collect(fn, main, index) })
		fn.ClosureVars = slices.DeleteFunc(fn.ClosureVars, func(v *ir.Name) bool { return cells[v.Canonical()] != nil })
	}
	if base.Errors() != 0 {
		return true
	}
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, publicationMethod)
	main.Dcl = slices.DeleteFunc(main.Dcl, func(x *ir.Name) bool { return cells[x] != nil })
	pkg.Externs = slices.DeleteFunc(pkg.Externs, func(x *ir.Name) bool { return cells[x] != nil })
	plan.slots.collect(pkg, main, workers, &plan)
	// An atomic input may also be read or replaced under a mutex.
	// Select all its aliases together. The capture pass must still
	// promote and check the shared binding, including main's writes.
	plan.slots.selectComponents(true)
	for _, n := range plan.snapshots {
		if plan.slots.lookup(n).group == nil {
			reject(n, "atomic pointer snapshot must be non-nil, immutable and used only through checked operations")
			return true
		}
	}
	if !plan.identities(main, workers, order, tasks.cycles) {
		return true
	}
	// Use source order to give the generated declarations stable names.
	for _, x := range order {
		c := cells[x]
		c.declare(pkg, x)
	}
	tasks.versionWrites = make(map[*ir.Name]bool)
	plan.slots.apply(pkg, tasks.versionWrites, &plan)
	return true
}

type publicationPlan struct {
	values      pointerValues
	cells       map[*ir.Name]*publication
	slots       versionSlots
	ops         map[*ir.CallExpr]*publicationOp
	snapshots   []ir.Node
	comparisons map[*ir.BinaryExpr]*versionSlot
	ids         map[ir.Node]childIndex
}

type publicationOp struct {
	cell   *publication
	method string
	inputs []versionInput
	index  int // top-level statement in main, or outermost launch
	worker bool
}

type versionInput struct {
	source  ir.Node
	slot    *versionSlot // a saved snapshot, otherwise a fresh allocation
	initial ir.Node
}

// Keep the original pointer types until all copies, projections and
// identity observations have been checked. The compiler can then choose
// a representation for an entire family of communicating cells.
func (p *publicationPlan) collect(fn, main *ir.Func, index int) {
	var visit func(ir.Node) ir.Node
	visit = func(n ir.Node) ir.Node {
		if as, ok := n.(*ir.AssignStmt); ok && fn == main && as.Y == nil {
			if x, ok := as.X.(*ir.Name); ok && p.cells[x] != nil && recordDecl(as, x) {
				return typecheck.Stmt(ir.NewBlockStmt(as.Pos(), nil))
			}
		}
		if call, ok := n.(*ir.CallExpr); ok {
			if x, method, args := p.values.access(call); x != nil {
				c := p.cells[x]
				if c == nil || index <= c.index && c.first != call {
					reject(call, "atomic pointer requires an unconditional Store before any read or worker launch")
					return n
				}
				op := &publicationOp{cell: c, method: method, index: index, worker: fn != main}
				c.operations = append(c.operations, call)
				p.ops[call] = op
				for _, src := range args {
					input := versionInput{source: src}
					if fresh := localCell(fn, x, src); fresh != nil {
						input.initial = fresh.init
						if fresh.init != nil {
							visit(fresh.init)
						}
					} else {
						visit(src)
						input.slot = p.slots.lookup(src)
						if input.slot == nil {
							if p.values[call] != nil {
								reject(src, "atomic.Value pointer requires a fresh non-nil allocation or a proven immutable snapshot")
							} else {
								reject(call, "atomic pointer publication requires a fresh value or a proven immutable snapshot")
							}
							return n
						}
						input.slot.published = true
						p.snapshots = append(p.snapshots, src)
						c.identity.link(&input.slot.identity)
					}
					op.inputs = append(op.inputs, input)
				}
				if method == "CompareAndSwap" {
					c.identity.observed = true
					c.usesCAS = true
				}
				if method == "Swap" || method == "Load" {
					s := &versionSlot{published: true, initialized: true, storage: call}
					c.identity.link(&s.identity)
					p.snapshots = append(p.snapshots, call)
					p.slots[call] = s
				}
				return n
			}
		}
		if publicationType(n.Type()) || n.Type() != nil && n.Type().IsPtr() && publicationType(n.Type().Elem()) {
			reject(n, "atomic pointer requires a direct Load, Store, Swap or CompareAndSwap on a stable variable")
			return n
		}
		ir.EditChildrenWithHidden(n, visit)
		return n
	}
	for i, stmt := range fn.Body {
		if fn == main {
			index = i
		}
		fn.Body[i] = visit(stmt)
	}
}

func (p *publicationPlan) lower(call *ir.CallExpr, op *publicationOp, edit func(ir.Node) ir.Node) ir.Node {
	c := op.cell
	target := c.method(op.method)
	var args ir.Nodes
	for _, arg := range op.inputs {
		if arg.slot != nil {
			args = append(args, edit(arg.source))
		} else {
			t := arg.source.Type().Elem()
			value := arg.initial
			if value == nil {
				value = typecheck.Expr(ir.NewZero(call.Pos(), t))
			} else {
				value = edit(value)
			}
			args = append(args, p.wrap(arg.source, value, c.identity.layout))
		}
	}
	// Retain the original node. Joined loop intervals and range proofs
	// use call identity to track stores and all possible producers.
	helper := typecheck.Call(call.Pos(), target.Nname, args, false).(*ir.CallExpr)
	call.Fun, call.Args = helper.Fun, helper.Args
	call.SetType(helper.Type())
	return call
}

func (c *publication) declare(pkg *ir.Package, x *ir.Name) {
	t := c.payload
	if c.identity.layout != nil {
		t = c.identity.layout
	}
	c.guardedPublication.declare(pkg, x, "ownership.", t, c.lock, func(a, b ir.Node) ir.Node {
		return ir.NewBinaryExpr(a.Pos(), ir.OEQ, versionPart(a, 1), versionPart(b, 1))
	})
}

// A guard can cover multiple typed cells whose updates must be atomic
// together. Keep storage independent of whether the operation copies a
// shared snapshot or transfers the last private owner.
type publicationStorage struct {
	guard, value *ir.Name
}

func (c *publicationStorage) allocate(pkg *ir.Package, x *ir.Name, prefix string, t, lock *types.Type) int {
	pos := x.Pos()
	// Each publication pass can remove globals before the next one
	// runs. Keep their synthesized symbols in distinct namespaces.
	id := len(pkg.Externs)
	value := ir.NewNameAt(pos, typecheck.LookupNum(prefix+"value", id), t)
	value.Class = ir.PEXTERN
	c.value = value
	pkg.Externs = append(pkg.Externs, value)
	if c.guard == nil {
		c.guard = ir.NewNameAt(pos, typecheck.LookupNum(prefix+"guard", id), lock)
		c.guard.Class = ir.PEXTERN
		c.guard.SetAddrtaken(true)
		pkg.Externs = append(pkg.Externs, c.guard)
	}
	if t.IsArray() || t.IsStruct() && !smallAggregate(t) {
		pkg.OwnershipSharedStorage.Add(value)
	}
	return id
}

// Pointer publications compare identities. Value publications compare
// concrete values. Both protocols serialize a typed copy at one address.
type guardedPublication struct {
	publicationStorage
	loadOrStore            *ir.Func
	insertIfAbsent         bool
	load, store, swap, cas *ir.Func
	usesCAS                bool
}

func (c *guardedPublication) method(op string) *ir.Func {
	switch op {
	case "LoadOrStore":
		return c.loadOrStore
	case "Load":
		return c.load
	case "Store":
		return c.store
	case "Swap":
		return c.swap
	case "CompareAndSwap":
		return c.cas
	}
	return nil
}

// Keep the critical section to typed copies. A call evaluates the
// entire Store argument before acquiring the guard, and releases it
// before evaluating any consumer of Load, including on short-circuit
// paths. All helpers pass through the ordinary mutex and exit audits.
func (c *guardedPublication) declare(pkg *ir.Package, x *ir.Name, prefix string, t, lock *types.Type, equal func(ir.Node, ir.Node) ir.Node) {
	pos := x.Pos()
	id := c.allocate(pkg, x, prefix, t, lock)
	value := c.value
	helper := func(op string) *ir.Func {
		var params, results []*types.Field
		if op == "CAS" {
			params = []*types.Field{types.NewField(pos, typecheck.Lookup("expected"), t), types.NewField(pos, typecheck.Lookup("next"), t)}
		} else if op != "Load" {
			params = []*types.Field{types.NewField(pos, typecheck.Lookup("next"), t)}
		}
		if op == "CAS" {
			results = []*types.Field{types.NewField(pos, typecheck.Lookup("swapped"), types.Types[types.TBOOL])}
		} else if op != "Store" {
			results = []*types.Field{types.NewField(pos, typecheck.Lookup("old"), t)}
		}
		fn := ir.NewFunc(pos, pos, typecheck.LookupNum(prefix+op, id), types.NewSignature(nil, params, results))
		typecheck.DeclFunc(fn)
		defer typecheck.FinishFuncBody()
		fn.Body.Append(publicationLock(c.guard, "Lock"))
		var result *ir.Name
		if len(results) != 0 {
			result = fn.Dcl[len(params)]
		}
		assign := func(x, y ir.Node) ir.Node { return typecheck.Stmt(ir.NewAssignStmt(pos, x, y)) }
		if op == "CAS" {
			same := equal(value, fn.Dcl[0])
			fn.Body.Append(assign(result, same))
			fn.Body.Append(typecheck.Stmt(ir.NewIfStmt(pos, result, ir.Nodes{assign(value, fn.Dcl[1])}, nil)))
		} else {
			if result != nil {
				fn.Body.Append(assign(result, value))
			}
			if op == "LoadOrStore" {
				// On a miss return the inserted payload, retaining the
				// original false presence bit as the loaded result.
				missing := ir.NewUnaryExpr(pos, ir.ONOT, versionPart(result, 1))
				insert := ir.Nodes{assign(value, fn.Dcl[0]), assign(versionPart(result, 0), versionPart(fn.Dcl[0], 0))}
				fn.Body.Append(typecheck.Stmt(ir.NewIfStmt(pos, missing, insert, nil)))
			} else if len(params) != 0 {
				fn.Body.Append(assign(value, fn.Dcl[0]))
			}
		}
		fn.Body.Append(publicationLock(c.guard, "Unlock"))
		if result != nil {
			fn.Body.Append(typecheck.Stmt(ir.NewReturnStmt(pos, ir.Nodes{result})))
		}
		return fn
	}
	c.load, c.store, c.swap = helper("Load"), helper("Store"), helper("Swap")
	if c.insertIfAbsent {
		c.loadOrStore = helper("LoadOrStore")
	}
	if c.usesCAS {
		c.cas = helper("CAS")
	}
}

func publicationLock(guard *ir.Name, op string) ir.Node {
	pos := guard.Pos()
	addr := typecheck.Expr(ir.NewAddrExpr(pos, guard))
	sel := typecheck.NewMethodExpr(pos, addr.Type(), typecheck.Lookup(op))
	return typecheck.Call(pos, sel, ir.Nodes{addr}, false)
}
