// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// A store that provably fails still evaluates the RHS and commits the
// preceding stores. Separate the two phases before ownership inference so
// each acquisition has a normal drop slot, including on earlier failures.
type failingStore struct {
	lhs, rhs ir.Nodes
	target   *ir.IndexExpr
	vector   *ir.Name
	def      *ir.AssignStmt
	size     int64
	elements []*ir.Name
	channel  *ir.Name
	sends    int
}

func terminalStore(stmt ir.Node) *failingStore {
	if len(stmt.Init()) != 0 {
		return nil
	}
	var p failingStore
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
		if idx, ok := x.(*ir.IndexExpr); ok && idx.Op() == ir.OINDEX && p.target == nil && pointer(idx.Type()) {
			p.target = idx
			p.vector, _ = idx.X.(*ir.Name)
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

// Only a private, unmodified positional literal or zero array is eligible.
// Its elements are read-only loans. No slot binding may change between
// creating the literal and taking the snapshots at defer registration.
func (p *failingStore) definitions(fn *ir.Func, prefix ir.Nodes) bool {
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
			p.def = as
			if as.Y == nil && p.vector.Type().IsArray() {
				p.size = p.vector.Type().NumElem()
				continue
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
	i := p.target.Index
	if len(i.Init()) != 0 {
		return false
	}
	if v, ok := i.(*ir.Name); ok {
		as, ok := v.Defn.(*ir.AssignStmt)
		if !ok || as.X != v || as.Y == nil || ir.Reassigned(v) || !slices.Contains(prefix, ir.Node(as)) {
			return false
		}
		i = as.Y
	}
	if len(i.Init()) != 0 {
		return false
	}
	if l, ok := i.(*ir.UnaryExpr); ok && l.Op() == ir.OLEN && l.X == p.vector {
		return true
	}
	return i.Op() == ir.OLITERAL && uint64(bound(i, -1)) >= uint64(p.size)
}

// Account for every use, including nested literals. A vector used only
// for len and checked loads from the handler needs no backing storage.
// A private channel has exactly its initial sends and one receive. The
// channel checker independently verifies capacity, readiness and moves.
func (p *failingStore) projections(fn, handler *ir.Func) (map[ir.Node]ir.Node, bool) {
	uses := map[*ir.Name]int{p.vector: -2} // definition and failing store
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
			if !ok || test.Op() != ir.OEQ && test.Op() != ir.ONE || !ir.IsNil(test.Y) || len(test.Y.Init()) != 0 {
				return
			}
			operand = test.X
		}
		idx, ok := operand.(*ir.IndexExpr)
		if !ok || idx.Op() != ir.OINDEX || len(idx.Init()) != 0 || len(idx.Index.Init()) != 0 {
			return
		}
		v, ok := idx.X.(*ir.Name)
		if !ok || v.Outer != p.vector {
			return
		}
		i := bound(idx.Index, -1)
		if i < 0 || i >= p.size {
			return
		}
		if len(p.elements) == 0 {
			edits[n] = ir.NewBasicLit(n.Pos(), n.Type(), constant.MakeBool(n.Op() == ir.OEQ))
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
	for _, n := range uses {
		if n != 0 {
			return nil, false
		}
	}
	return edits, true
}

// The last statement is the only operation protected by this handler.
// If it is a receive, the senders have already completed and no other
// receiver can interfere. Only a bounds failure can then reach the guard.
// The panic value is unobservable under recoveryHandlers' guard contract.
func lowerFailingStore(fn *ir.Func, d *ir.GoDeferStmt, handler *ir.Func) int {
	last := len(fn.Body) - 1
	if last < 1 || fn.Body[last-1] != d {
		return 0
	}
	p := terminalStore(fn.Body[last])
	if p == nil || !p.definitions(fn, fn.Body[:last-1]) {
		return 0
	}
	edits, ok := p.projections(fn, handler)
	if !ok {
		return 0
	}

	handler.ClosureVars = slices.DeleteFunc(handler.ClosureVars, func(v *ir.Name) bool {
		return v.Outer == p.vector || p.channel != nil && v.Outer == p.channel
	})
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
		if x == p.target {
			break
		}
		body.Append(typecheck.Stmt(ir.NewAssignStmt(x.Pos(), x, values[i])))
	}
	pos := p.target.Pos()
	body.Append(typecheck.Stmt(ir.NewUnaryExpr(pos, ir.OPANIC, ir.NewInt(pos, 1))))
	fn.Body = body
	return len(frozen)
}
