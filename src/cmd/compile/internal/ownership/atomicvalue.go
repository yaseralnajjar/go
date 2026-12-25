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

func atomicValueType(t *types.Type) bool {
	return t != nil && t.IsStruct() && t.Sym() != nil && t.Sym().Pkg.Path == "sync/atomic" && t.Sym().Name == "Value"
}

// The source declaration has no executable entry. Require the same
// concrete receiver and interface signature on both sides of an import.
func snapshotReceiver(fn *ir.Func, path string, matches func(*types.Type) bool) *types.Type {
	if fn == nil || fn.Sym() == nil || fn.Sym().Pkg.Path != path || fn.Sym().Linkname != "" || fn.Wrapper() || fn.ABIWrapper() || len(fn.Body) != 0 {
		return nil
	}
	sig := fn.Type()
	r := sig.Recv()
	if r == nil || !r.Type.IsPtr() || sig.HasShape() || sig.IsVariadic() {
		return nil
	}
	t := r.Type.Elem()
	if !matches(t) || t.NumFields() != 2 {
		return nil
	}
	return t
}

func valueMethod(fn *ir.Func) string {
	t := snapshotReceiver(fn, "sync/atomic", atomicValueType)
	if t == nil || !mutexType(t.Field(1).Type) {
		return ""
	}
	sig := fn.Type()
	for _, p := range sig.Params() {
		if !p.Type.IsEmptyInterface() {
			return ""
		}
	}
	_, op := types.SplitMethSuffix(fn.Sym().Name)
	n, m := sig.NumParams(), sig.NumResults()
	switch op {
	case ".Load":
		if n == 0 && m == 1 && sig.Result(0).Type.IsEmptyInterface() {
			return "Load"
		}
	case ".Store":
		if n == 1 && m == 0 {
			return "Store"
		}
	case ".Swap":
		if n == 1 && m == 1 && sig.Result(0).Type.IsEmptyInterface() {
			return "Swap"
		}
	case ".CompareAndSwap":
		if n == 2 && m == 1 && sig.Result(0).Type == types.Types[types.TBOOL] {
			return "CompareAndSwap"
		}
	}
	return ""
}

func valueCall(call *ir.CallExpr) (*ir.Name, string) {
	return snapshotCall(call, atomicValueType, valueMethod)
}

func snapshotCall(call *ir.CallExpr, matches func(*types.Type) bool, method func(*ir.Func) string) (*ir.Name, string) {
	x, sel := directSyncCall(call)
	if x == nil || !matches(x.Type()) || len(call.Init()) != 0 || call.IsDDD || call.DeferAt != nil || call.RType != nil || sel.Selection == nil || sel.Selection.Sym != sel.Sel {
		return nil, ""
	}
	name := ir.MethodExprName(sel)
	if name == nil || name.Func == nil {
		return nil, ""
	}
	op := method(name.Func)
	if op == "" || op != sel.Sel.Name || len(call.Args) != name.Func.Type().NumParams()+1 || !types.IdenticalStrict(name.Func.Type().Recv().Type.Elem(), x.Type()) {
		return nil, ""
	}
	return x.Canonical(), op
}

// Infer one concrete payload per cell. The presence bit distinguishes
// an empty Value from a published zero. Copy both under the same lock
// so a comma-ok assertion never tests a different generation.
type valueCell struct {
	guardedPublication
	indirect        bool // copy a frozen pointee when no use observes its address
	payload, layout *types.Type
	present         map[ir.Node]bool
	text            *snapshotText
	factory         *ir.Func   // one verified message constructor, or nil for ordinary values
	channels        []*ir.Name // nonzero identity is the index plus one
}

type valueAccess struct {
	cell *valueCell
	op   string
	args ir.Nodes // unboxed payloads, nil for an empty CAS expectation
}

type snapshotProjection struct {
	slot *ir.Name
	cell *valueCell
}

type valuePlan struct {
	factories   messagePublications
	projections map[*ir.Name]snapshotProjection
	cells       map[*ir.Name]*valueCell
	order       []*ir.Name
	calls       map[*ir.CallExpr]valueAccess
	saved       map[*ir.Name]*valueCell
	handles     channelChoices // asserted identities awaiting a checked channel use
	pointers    pointerValues
}

func (p *valuePlan) record(call *ir.CallExpr) {
	x, op := valueCall(call)
	if x == nil {
		return
	}
	c := p.cells[x]
	if c == nil {
		c = &valueCell{present: make(map[ir.Node]bool)}
		p.cells[x] = c
		p.order = append(p.order, x)
	}
	a := valueAccess{cell: c, op: op}
	for i, arg := range call.Args[1:] {
		if op == "CompareAndSwap" && i == 0 && plainNil(arg) {
			a.args = append(a.args, nil)
			continue
		}
		box, ok := arg.(*ir.ConvExpr)
		if !ok || box.Op() != ir.OCONVIFACE || len(box.Init()) != 0 || !box.Type().IsEmptyInterface() || box.X.Type().HasShape() {
			reject(arg, "atomic.Value requires a non-nil snapshot with a known type and lifetime")
			return
		}
		t := box.X.Type()
		if c.payload != nil && (!types.IdenticalStrict(c.payload, t) || c.factory != p.factories[call]) {
			reject(arg, "atomic.Value operations must use one concrete type")
			return
		}
		c.payload, c.factory = t, p.factories[call]
		value := box.X
		switch {
		case packageField(t), pointer(t) && t.Sym() == nil && packageField(t.Elem()) && !plainNil(box.X):
		case t.IsChan():
			ch := workerChannel(value)
			if ch == nil || !ch.Type().IsChan() || !types.IdenticalStrict(t.Elem(), ch.Type().Elem()) {
				reject(arg, "atomic.Value requires a stable channel identity")
				return
			}
			value = c.identity(value, ch.Canonical())
		default:
			if c.text == nil {
				c.text = newSnapshotText(t)
			}
			if c.text == nil {
				reject(arg, "atomic.Value requires a non-nil snapshot with a known type and lifetime")
				return
			}
			value = c.text.encode(value)
			if value == nil {
				reject(arg, "atomic.Value requires a constant string or a record literal with constant string fields")
				return
			}
		}
		a.args = append(a.args, value)
	}
	c.usesCAS = c.usesCAS || op == "CompareAndSwap"
	p.calls[call] = a
}

func (c *valueCell) declare(pkg *ir.Package, x *ir.Name, prefix string) {
	if c.payload == nil {
		// No writes anywhere in the closed graph. The only information
		// a Load can return is absence. Keep verifying every reference.
		return
	}

	// Preserve the actual pointer until the alias graph has accounted
	// for readers and writers through both atomic APIs.
	if c.payload.IsPtr() && !c.indirect {
		c.layout = c.payload
		return
	}
	payload := c.payload
	if c.indirect {
		payload = payload.Elem()
	}
	if c.text != nil {
		payload = c.text.layout
		c.text.declare(x, prefix, len(pkg.Externs))
	}
	if len(c.channels) != 0 {
		payload = types.Types[types.TINT]
	}
	c.layout = types.NewStruct([]*types.Field{
		types.NewField(x.Pos(), typecheck.Lookup("Payload"), payload),
		types.NewField(x.Pos(), typecheck.Lookup("Present"), types.Types[types.TBOOL]),
	})
	types.CalcSize(c.layout)
	if !packageField(c.layout) {
		reject(x, "atomic.Value snapshot exceeds the guarded copy limit")
		return
	}
	c.guardedPublication.declare(pkg, x, prefix, c.layout, x.Type().Field(1).Type, func(a, b ir.Node) ir.Node {
		// The empty representation has a zero payload, never a stale value.
		present := ir.NewBinaryExpr(a.Pos(), ir.OEQ, versionPart(a, 1), versionPart(b, 1))
		equal := snapshotEqual(versionPart(a, 0), versionPart(b, 0))
		return ir.NewLogicalExpr(a.Pos(), ir.OANDAND, present, equal)
	})
}

func (tasks *taskChecks) lowerAtomicValues(pkg *ir.Package, pointers pointerValues, factories messagePublications) bool {
	var main *ir.Func
	p := valuePlan{
		cells:       make(map[*ir.Name]*valueCell),
		calls:       make(map[*ir.CallExpr]valueAccess),
		pointers:    pointers,
		factories:   factories,
		projections: make(map[*ir.Name]snapshotProjection),
		saved:       make(map[*ir.Name]*valueCell),
	}
	for _, fn := range pkg.Funcs {
		if frameMain(fn) {
			main = fn
		}
		ir.Visit(fn, func(n ir.Node) {
			if call, ok := n.(*ir.CallExpr); ok {
				p.record(call)
			}
		})
	}
	// Message lowering replaced the box with text. Losing its constructor
	// between the two passes would allow a source string assertion.
	for call, factory := range factories {
		if a := p.calls[call]; a.cell == nil || a.cell.factory != factory {
			reject(call, "atomic.Value lost the published error type")
			return true
		}
	}
	if len(p.cells) == 0 || base.Errors() != 0 {
		return len(p.cells) != 0
	}
	var locals ir.NameSet
	workers := make(workerRoots)
	for _, fn := range pkg.Funcs {
		ir.Visit(fn, func(n ir.Node) {
			as, ok := n.(*ir.AssignStmt)
			if !ok || !as.Def {
				return
			}
			x, ok := as.X.(*ir.Name)
			if !ok || !recordDecl(as, x) || x.Defn != as || x.Class != ir.PAUTO || !sourceName(fn, x) || !x.Type().IsEmptyInterface() || x.Addrtaken() {
				return
			}
			if _, c := p.read(as.Y); c != nil && c.payload != nil {
				p.saved[x] = c
			}
		})
	}
	if main != nil {
		if !entryFrame(main) || functionReferences(pkg)[main] != 0 {
			reject(main, "atomic.Value requires a single entry frame")
			return true
		}
		for _, n := range main.Body {
			if as, ok := n.(*ir.AssignStmt); ok && as.Y == nil {
				if x, ok := as.X.(*ir.Name); ok && p.cells[x] != nil && recordDecl(as, x) {
					locals.Add(x)
				}
			}
		}
		if !tasks.walkWorkers(main, func(fn *ir.Func, _, _ *ir.RangeStmt, o workerOrigin) { workers[fn] = o }) {
			reject(main, "atomic.Value requires a complete worker tree")
			return true
		}
		p.provePresence(main, nil)
	}
	for _, x := range p.order {
		local := x.Class == ir.PAUTO && x.Curfn == main && !x.AutoTemp() && locals.Has(x)
		global := x.Class == ir.PEXTERN && x.Sym().Pkg == types.LocalPkg && !types.IsExported(x.Sym().Name) && x.Sym().Linkname == "" && x.Defn == nil
		if !local && !global {
			reject(x, "atomic.Value requires a stable variable in main or private package storage")
			return true
		}
	}
	if !p.checkChannelRoots(main) {
		return true
	}
	original := pkg.Funcs
	for _, x := range p.order {
		p.cells[x].declare(pkg, x, "snapshot.")
	}
	if base.Errors() != 0 {
		return true
	}
	for _, fn := range original {
		if fn != main {
			p.provePresence(fn, workers[fn].root)
		}
		for _, v := range fn.ClosureVars {
			if p.saved[v.Canonical()] != nil {
				reject(v, "a saved atomic.Value result cannot be captured")
				return true
			}
		}
	}
	for x, c := range p.saved {
		x.SetType(c.layout)
	}
	remove := func(x *ir.Name) bool { return p.cells[x.Canonical()] != nil }
	for _, fn := range original {
		ir.WithFunc(fn, func() {
			if p.handles != nil {
				lowerReceiveValues(fn)
			}
			for i, stmt := range fn.Body {
				fn.Body[i] = p.rewrite(fn, stmt)
			}
			if len(p.projections) != 0 {
				p.checkProjections(fn)
			}
			if len(p.handles) != 0 && base.Errors() == 0 {
				p.handles.expand(fn, main, workers[fn].root)
			}
		})
		fn.ClosureVars = slices.DeleteFunc(fn.ClosureVars, remove)
	}
	if main != nil {
		main.Dcl = slices.DeleteFunc(main.Dcl, remove)
	}
	pkg.Externs = slices.DeleteFunc(pkg.Externs, remove)
	return true
}

// These operations read the previous generation before changing it.
func (p *valuePlan) read(n ir.Node) (*ir.CallExpr, *valueCell) {
	call, _ := n.(*ir.CallExpr)
	a := p.calls[call]
	if a.op == "Load" || a.op == "Swap" {
		return call, a.cell
	}
	return nil, nil
}

// Compare typed fields, not padding. Blank fields do not participate
// in Go equality and floating-point fields retain their usual NaN
// and signed-zero semantics. Both operands are already stable copies.
func snapshotEqual(a, b ir.Node) ir.Node {
	t, pos := a.Type(), a.Pos()
	if scalar(t) {
		return ir.NewBinaryExpr(pos, ir.OEQ, a, b)
	}
	var same ir.Node
	add := func(left, right ir.Node) {
		eq := snapshotEqual(left, right)
		if same == nil {
			same = eq
		} else {
			same = ir.NewLogicalExpr(pos, ir.OANDAND, same, eq)
		}
	}
	if t.IsArray() {
		for i := range t.NumElem() {
			elem := func(v ir.Node) ir.Node { return typecheck.Expr(ir.NewIndexExpr(pos, v, ir.NewInt(pos, i))) }
			add(elem(a), elem(b))
		}
	} else {
		for i, f := range t.Fields() {
			if !f.Sym.IsBlank() {
				add(versionPart(a, i), versionPart(b, i))
			}
		}
	}
	if same == nil {
		return ir.NewBool(pos, true)
	}
	return same
}
