// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A terminal indexed store evaluates the RHS and commits all preceding
// stores before it can fail. Separate those phases before ownership
// inference so each acquisition has a drop slot, even on earlier failures.
type indexedStore struct {
	lhs, rhs ir.Nodes
	indices  map[*ir.IndexExpr]ir.Node // nil value denotes a guaranteed bounds failure
	nilTests map[ir.Node]int64
	loads    map[ir.Node]int64 // guarded scalar projections in the deferred handler
	mayStore bool
	vector   *ir.Name
	def      *ir.AssignStmt
	size     int64
	elements []*ir.Name
	channel  *ir.Name
	sends    int
}

func terminalStore(stmt ir.Node) *indexedStore {
	if len(stmt.Init()) != 0 {
		return nil
	}
	var p indexedStore
	switch n := stmt.(type) {
	case *ir.AssignStmt:
		p.lhs, p.rhs = ir.Nodes{n.X}, ir.Nodes{n.Y}
	case *ir.AssignListStmt:
		if n.Op() != ir.OAS2 || n.Def || len(n.Lhs) != len(n.Rhs) {
			return nil
		}
		p.lhs, p.rhs = n.Lhs, n.Rhs
	case *ir.SelectStmt:
		if n.Label != nil {
			return nil
		}
		for _, clause := range n.Cases {
			if len(clause.Init()) != 0 || len(clause.Body) != 0 {
				return nil
			}
			if clause.Comm == nil {
				continue
			}
			a, ok := clause.Comm.(*ir.AssignListStmt)
			if !ok || a.Op() != ir.OSELRECV2 || a.Def || len(a.Init()) != 0 ||
				len(a.Lhs) != 2 || !ir.IsBlank(a.Lhs[1]) || len(a.Rhs) != 1 || p.lhs != nil {
				return nil
			}
			p.lhs, p.rhs = a.Lhs[:1], a.Rhs
		}
	default:
		return nil
	}
	if len(p.lhs) == 0 {
		return nil
	}
	for i, x := range p.lhs {
		if x == nil || x.Type() == nil || len(x.Init()) != 0 || p.rhs[i] == nil || len(p.rhs[i].Init()) != 0 {
			return nil
		}
		if idx, ok := x.(*ir.IndexExpr); ok && idx.Op() == ir.OINDEX && pointer(idx.Type()) {
			v, ok := idx.X.(*ir.Name)
			if !ok || idx.RType != nil || p.vector != nil && p.vector != v {
				return nil
			}
			if p.vector == nil {
				p.vector = v
				p.indices = make(map[*ir.IndexExpr]ir.Node)
			}
			p.indices[idx] = idx.Index
		} else if x.Op() != ir.ONAME || !pointer(x.Type()) {
			return nil
		}
		switch y := p.rhs[i].(type) {
		case *ir.CallExpr:
			if !freshPointerCall(y, true) {
				return nil
			}
		case *ir.UnaryExpr:
			if y.Op() != ir.ORECV || len(p.rhs) != 1 {
				return nil
			}
			p.channel, _ = y.X.(*ir.Name)
			if p.channel == nil || p.channel.Addrtaken() {
				return nil
			}
		default:
			return nil
		}
	}
	if p.vector == nil || p.vector.Class != ir.PAUTO || p.vector.Addrtaken() ||
		!p.vector.Type().IsArray() && !p.vector.Type().IsSlice() {
		return nil
	}
	return &p
}

// shortDefinition recognizes a single new local with no hidden
// statements besides its declaration. The caller must still prove
// that evaluating the right-hand side is safe.
func shortDefinition(fn *ir.Func, stmt ir.Node) (*ir.Name, ir.Node) {
	as, ok := stmt.(*ir.AssignStmt)
	if !ok || as.Op() != ir.OAS || !as.Def || as.Y == nil || len(as.Y.Init()) != 0 {
		return nil, nil
	}
	x := recordLocal(fn, as)
	if x == nil || x.Defn != as || !simpleDefinition(as, x) || !types.Identical(x.Type(), as.Y.Type()) {
		return nil, nil
	}
	return x, as.Y
}

func simpleDefinition(as *ir.AssignStmt, name *ir.Name) bool {
	switch init := as.Init(); len(init) {
	case 0:
		return true
	case 1:
		d, ok := init[0].(*ir.Decl)
		return ok && d.X == name && d.Op() == ir.ODCL
	}
	return false
}

// Only a private positional literal or zero-initialized container is eligible.
// Its elements are read-only loans. No slot binding may change between
// creating the literal and taking the snapshots at defer registration.
func (p *indexedStore) definitions(fn *ir.Func, prefix ir.Nodes) bool {
	for _, stmt := range prefix {
		if s, ok := stmt.(*ir.SendStmt); ok && s.Chan == p.channel {
			if len(s.Init()) != 0 || len(s.Value.Init()) != 0 {
				return false
			}
			if s.Value.Op() != ir.ONAME {
				call, ok := s.Value.(*ir.CallExpr)
				if !ok || !freshPointerCall(call, true) {
					return false
				}
			}
			p.sends++
		}
		as, ok := stmt.(*ir.AssignStmt)
		if ok && as.X == p.vector {
			if p.def != nil || !simpleDefinition(as, p.vector) {
				return false
			}
			if !p.initialize(fn, as) {
				return false
			}
			continue
		}
		if len(p.elements) != 0 && ir.Any(stmt, func(n ir.Node) bool {
			v, _ := n.(*ir.Name)
			return n.Op() == ir.OCLOSURE || slices.Contains(p.elements, v)
		}) {
			return false
		}
	}
	if p.def == nil || p.vector.Curfn != fn {
		return false
	}
	if p.channel != nil {
		as, ok := p.channel.Defn.(*ir.AssignStmt)
		if !ok || as.X != p.channel || as.Y == nil || as.Y.Op() != ir.OMAKECHAN ||
			!slices.Contains(prefix, ir.Node(as)) || p.sends == 0 {
			return false
		}
	}
	var writes ir.ReassignOracle
	writes.Init(fn)
	for idx, i := range p.indices {
		value, ok := stableStoreIndex(fn, &writes, i)
		if !ok {
			return false
		}
		if l, ok := value.(*ir.UnaryExpr); ok && l.Op() == ir.OLEN && l.X == p.vector ||
			value.Op() == ir.OLITERAL && uint64(bound(value, -1)) >= uint64(p.size) || p.size == 0 {
			p.indices[idx] = nil
		} else {
			p.mayStore = true
		}
	}
	// A nonempty literal is projected from its original bindings.
	// A second store might see a binding installed by the first.
	return len(p.elements) == 0 || len(p.indices) == 1
}

func (p *indexedStore) initialize(fn *ir.Func, as *ir.AssignStmt) bool {
	p.def = as
	if as.Y == nil && p.vector.Type().IsArray() {
		p.size = p.vector.Type().NumElem()
		return true
	}
	if m, ok := as.Y.(*ir.MakeExpr); ok && m.Op() == ir.OMAKESLICE {
		if len(m.Init()) != 0 || m.Len == nil || len(m.Len.Init()) != 0 || m.Cap != nil {
			return false
		}
		p.size = bound(m.Len, -1)
		if p.size < 0 || p.size > 64 {
			return false
		}
		return true
	}
	lit, ok := as.Y.(*ir.CompLitExpr)
	if !ok || len(lit.Init()) != 0 || lit.Op() != ir.OSLICELIT && lit.Op() != ir.OARRAYLIT {
		return false
	}
	p.size = int64(len(lit.List))
	if lit.Op() == ir.OSLICELIT && p.size != lit.Len || lit.Op() == ir.OARRAYLIT && p.size != lit.Type().NumElem() {
		return false
	}
	for _, elem := range lit.List {
		v, ok := elem.(*ir.Name)
		if !ok || v.Curfn != fn || v.Class != ir.PAUTO || v.Addrtaken() || !pointer(v.Type()) {
			return false
		}
		p.elements = append(p.elements, v)
	}
	return true
}

// The first phase evaluates the index before any stores. Reusing the
// name during the second phase is sound only if its value cannot change.
func stableStoreIndex(fn *ir.Func, writes *ir.ReassignOracle, i ir.Node) (ir.Node, bool) {
	if len(i.Init()) != 0 || !i.Type().IsInteger() {
		return nil, false
	}
	v, ok := i.(*ir.Name)
	if !ok {
		return i, i.Op() == ir.OLITERAL
	}
	if v.Curfn != fn || v.IsClosureVar() || v.AutoTemp() || v.Addrtaken() || writes.Reassigned(v) {
		return nil, false
	}
	if v.Class == ir.PPARAM {
		return v, true
	}
	if v.Class != ir.PAUTO {
		return nil, false
	}
	value := writes.StaticValue(v)
	// A copy through another variable is still read from the original
	// index slot. Use the definition only to prove a certain failure.
	if value != nil && types.Identical(value.Type(), v.Type()) && len(value.Init()) == 0 {
		return value, true
	}
	return v, true
}

// Account for every use, including nested literals. A vector used only
// for len and checked loads from the handler needs no backing storage.
// A private channel has exactly its initial sends and one receive. The
// channel checker independently verifies capacity, readiness and moves.
func (p *indexedStore) projections(fn, handler *ir.Func) (map[ir.Node]ir.Node, bool) {
	uses := map[*ir.Name]int{p.vector: -1 - len(p.indices)} // definition and destinations
	if p.channel != nil {
		uses[p.channel] = -2 - p.sends // make, sends and receive
	}
	ir.VisitFuncAndClosures(fn, func(n ir.Node) {
		switch x := n.(type) {
		case *ir.Name:
			if _, ok := uses[x.Canonical()]; ok {
				uses[x.Canonical()]++
			}
		case *ir.Decl:
			if _, ok := uses[x.X]; ok {
				uses[x.X]--
			}
		}
	})
	edits := make(map[ir.Node]ir.Node)
	ir.VisitList(fn.Body, func(n ir.Node) {
		if l, ok := n.(*ir.UnaryExpr); ok && l.Op() == ir.OLEN && l.X == p.vector && len(l.Init()) == 0 {
			edits[l] = ir.NewBasicLit(l.Pos(), l.Type(), constant.MakeInt64(p.size))
			uses[p.vector]--
		}
	})
	observed := make(map[*ir.Name]bool)
	ir.VisitList(handler.Body, func(n ir.Node) {
		if len(n.Init()) != 0 {
			return
		}
		if l, ok := n.(*ir.UnaryExpr); ok && l.Op() == ir.OLEN {
			if v, ok := l.X.(*ir.Name); ok && v.IsClosureVar() {
				switch v.Outer {
				case p.vector:
					edits[l] = ir.NewBasicLit(l.Pos(), l.Type(), constant.MakeInt64(p.size))
				case p.channel:
					if p.channel == nil {
						return
					}
					edits[l] = ir.NewBasicLit(l.Pos(), l.Type(), constant.MakeInt64(int64(p.sends-1)))
				default:
					return
				}
				uses[v.Outer]--
			}
		}
		operand := n
		if len(p.elements) == 0 {
			test, ok := n.(*ir.BinaryExpr)
			if !ok || test.Op() != ir.OEQ && test.Op() != ir.ONE {
				return
			}
			value, zero := test.X, test.Y
			if ir.IsNil(value) {
				value, zero = zero, value
			}
			if !ir.IsNil(zero) || len(zero.Init()) != 0 {
				return
			}
			operand = value
		}
		i, ok := p.constantSlot(operand)
		if !ok {
			return
		}
		if len(p.elements) == 0 {
			if p.mayStore {
				if p.nilTests == nil {
					p.nilTests = make(map[ir.Node]int64)
				}
				p.nilTests[n] = i
			} else {
				edits[n] = ir.NewBasicLit(n.Pos(), n.Type(), constant.MakeBool(n.Op() == ir.OEQ))
			}
		} else {
			x := p.elements[i]
			edits[n] = x
			observed[x] = true
		}
		uses[p.vector]--
	})
	for _, v := range p.elements {
		if !observed[v] {
			return nil, false // never erase an unchecked pointer use
		}
	}
	if uses[p.vector] > 0 && len(p.nilTests) != 0 && p.size <= 64 {
		p.collectLoads(handler)
		uses[p.vector] -= len(p.loads)
	}
	for _, n := range uses {
		if n != 0 {
			return nil, false
		}
	}
	return edits, true
}

// A dynamic store can succeed. The saved projections of the vector
// describe the failed store only. A handler that also runs on success
// must not observe those projections on the normal path.
func failureProjections(handler *ir.Func, cond *ir.Node, vector *ir.Name) bool {
	if cond == nil || (*cond).Op() != ir.ONE || len(handler.Body) != 1 {
		return false
	}
	guard, ok := handler.Body[0].(*ir.IfStmt)
	if !ok || len(guard.Init()) != 0 {
		return false
	}
	test := guard.Cond
	for test.Op() == ir.OANDAND && len(test.Init()) == 0 {
		test = test.(*ir.LogicalExpr).X
	}
	if test != *cond {
		return false
	}
	for _, stmt := range guard.Else {
		if ir.Any(stmt, func(n ir.Node) bool {
			x, ok := n.(*ir.Name)
			return ok && x.Canonical() == vector
		}) {
			return false
		}
	}
	return true
}

// The last statement is the only operation protected by this handler.
// If it is a receive, the senders have already completed and no other
// receiver can interfere. Only a bounds failure can then reach the guard.
// Keep the runtime fault kind for recovery tests in the handler.
func (observations *panicObservations) lowerTerminalStore(fn *ir.Func, d *ir.GoDeferStmt, handler *ir.Func, cond *ir.Node) int {
	last := len(fn.Body) - 1
	if last < 1 || fn.Body[last-1] != d {
		return 0
	}
	p := terminalStore(fn.Body[last])
	if p == nil || !p.definitions(fn, fn.Body[:last-1]) {
		return 0
	}
	if p.mayStore && len(p.elements) != 0 && !failureProjections(handler, cond, p.vector) {
		return 0
	}
	edits, ok := p.projections(fn, handler)
	if !ok || len(p.nilTests) != 0 && p.size > 64 {
		return 0
	}

	handler.ClosureVars = slices.DeleteFunc(handler.ClosureVars, func(v *ir.Name) bool {
		return v.Outer == p.vector || p.channel != nil && v.Outer == p.channel
	})
	mask, init := p.installMask(fn, handler, edits)
	payload, zero := p.installPayload(fn, handler, edits)
	// Keep original captures late. Append one frozen argument per root
	// in source order, even when the same root also has a late capture.
	frozen := make(map[*ir.Name]*ir.Name)
	for _, x := range p.elements {
		if frozen[x] == nil {
			frozen[x] = ir.NewClosureVar(x.Pos(), handler, x)
		}
	}
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if v, ok := edits[n]; ok {
			if x, ok := v.(*ir.Name); ok {
				return frozen[x]
			}
			return v
		}
		ir.EditChildren(n, edit)
		return n
	}
	for i, n := range handler.Body {
		handler.Body[i] = edit(n)
	}

	var body ir.Nodes
	save := func(v ir.Node) *ir.Name {
		as := ir.NewAssignStmt(v.Pos(), ir.BlankNode, v)
		x := bindOwnerSlot(fn, as, v.Type())
		body.Append(typecheck.Stmt(as))
		return x
	}
	for _, n := range fn.Body[:last] {
		if n == p.def && init != nil {
			body.Append(init)
		}
		if n == p.def && zero != nil {
			body.Append(zero)
		}
		if decl, ok := n.(*ir.Decl); ok && decl.X == p.vector || n == p.def {
			continue
		}
		if send, ok := n.(*ir.SendStmt); ok && send.Chan == p.channel && send.Value.Op() != ir.ONAME {
			send.Value = save(send.Value)
		}
		body.Append(edit(n))
	}
	values := make(ir.Nodes, len(p.rhs))
	for i, v := range p.rhs {
		values[i] = save(edit(v))
	}
	for i, x := range p.lhs {
		idx, ok := x.(*ir.IndexExpr)
		if !ok {
			body.Append(typecheck.Stmt(ir.NewAssignStmt(x.Pos(), x, values[i])))
			continue
		}
		pos := x.Pos()
		fail := typecheck.Stmt(ir.NewUnaryExpr(pos, ir.OPANIC, ir.NewInt(pos, 1)))
		// Preserve the bounds fault even when the only live observation
		// is a type assertion in the handler.
		if observations.bounds == nil {
			observations.bounds = make(map[ir.Node]bool)
		}
		observations.bounds[fail] = true
		v := p.indices[idx]
		if v == nil {
			body.Append(fail)
			break
		}
		// A conversion to uint64 also rejects every negative index.
		index := typecheck.Conv(v, types.Types[types.TUINT64])
		bad := ir.NewBinaryExpr(pos, ir.OGE, index, ir.NewInt(pos, p.size))
		body.Append(typecheck.Stmt(ir.NewIfStmt(pos, bad, ir.Nodes{fail}, nil)))
		if payload != nil {
			// The same immutable index just passed the unsigned bounds
			// check. Mark the slot present only after copying its value.
			dst := ir.NewIndexExpr(pos, payload, v)
			dst.SetBounded(true)
			body.Append(typecheck.Stmt(ir.NewAssignStmt(pos, dst, ir.NewStarExpr(pos, values[i]))))
		}
		if mask != nil {
			one := ir.NewBasicLit(pos, mask.Type(), constant.MakeInt64(1))
			bit := ir.NewBinaryExpr(pos, ir.OLSH, one, typecheck.Conv(v, mask.Type()))
			body.Append(typecheck.Stmt(ir.NewAssignOpStmt(pos, ir.OOR, mask, bit)))
		}
	}
	fn.Body = body
	return len(frozen)
}

// With a zero-initialized vector the only observable state is which
// elements are non-nil. Each fresh owner keeps its own drop slot.
// Publish a bit only when its store commits, and read the mask late
// in the handler, including on a failed acquisition or bounds check.
func (p *indexedStore) installMask(fn, handler *ir.Func, edits map[ir.Node]ir.Node) (*ir.Name, ir.Node) {
	if len(p.nilTests) == 0 {
		return nil, nil
	}
	pos := p.def.Pos()
	typ := types.Types[types.TUINT64]
	as := ir.NewAssignStmt(pos, ir.BlankNode, ir.NewZero(pos, typ))
	mask := bindOwnerSlot(fn, as, typ)
	init := typecheck.Stmt(as)
	capture := ir.NewClosureVar(pos, handler, mask)
	for test, off := range p.nilTests {
		pos := test.Pos()
		bit := ir.NewBasicLit(pos, typ, constant.MakeUint64(1<<off))
		bits := ir.NewBinaryExpr(pos, ir.OAND, capture, bit)
		edits[test] = typecheck.Expr(ir.NewBinaryExpr(pos, test.Op(), bits, ir.NewZero(pos, typ)))
		edits[test].SetType(test.Type())
	}
	return mask, init
}
