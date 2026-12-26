// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// A private channel can transport concrete values when every send
// agrees on the dynamic type of each interface field. Keep the original
// conversion metadata for the receiving end. A nil interface contributes
// no storage. An unchecked close would introduce a second shape (the
// zero value), so all channel references must be accounted for.
type messageShape struct {
	elem     *types.Type
	fields   []*types.Field // nil for a channel of interface values
	slots    []messageSlot
	sends    map[*ir.SendStmt][]messageOperand
	receives map[*ir.AssignStmt]bool
	refs     int
	payload  *types.Type
}

type messageSlot struct {
	typ   *types.Type
	box   *ir.ConvExpr
	index int
}

// Keep source evaluation order distinct from field order.
type messageOperand struct {
	field int
	expr  ir.Node
}

func (m *messageShape) operands(value ir.Node) ([]messageOperand, bool) {
	if m.fields == nil {
		return []messageOperand{{0, value}}, true
	}
	lit, ok := value.(*ir.CompLitExpr)
	if !ok || lit.Op() != ir.OSTRUCTLIT || len(lit.Init()) != 0 || !types.IdenticalStrict(lit.Type(), m.elem) {
		return nil, false
	}
	var ops []messageOperand
	for _, n := range lit.List {
		kv, ok := n.(*ir.StructKeyExpr)
		if !ok || len(kv.Init()) != 0 {
			return nil, false
		}
		i := slices.Index(m.fields, kv.Field)
		if i < 0 {
			return nil, false
		}
		ops = append(ops, messageOperand{i, kv.Value})
	}
	return ops, true
}

func (m *messageShape) send(s *ir.SendStmt) bool {
	ops, ok := m.operands(s.Value)
	if !ok || len(s.Init()) != 0 {
		return false
	}
	slots := make([]messageSlot, max(1, len(m.fields)))
	if m.fields == nil && !m.elem.IsInterface() {
		slots[0].typ = m.elem
	}
	for i, f := range m.fields {
		if !f.Type.IsInterface() {
			slots[i].typ = f.Type
		}
	}
	for i, op := range ops {
		t := m.elem
		if m.fields != nil {
			t = m.fields[op.field].Type
		}
		if !types.IdenticalStrict(t, op.expr.Type()) {
			return false
		}
		if !t.IsInterface() {
			continue
		}
		if op.expr.Op() == ir.ONIL && len(op.expr.Init()) == 0 {
			continue
		}
		box, ok := op.expr.(*ir.ConvExpr)
		if !ok || interfaceSource(box, t) != box.X || !packageField(box.X.Type()) {
			return false
		}
		slots[op.field] = messageSlot{typ: box.X.Type(), box: box}
		ops[i].expr = box.X
	}
	if m.slots == nil {
		m.slots = slots
	} else {
		for i, s := range slots {
			old := m.slots[i].typ
			if s.typ != old && (s.typ == nil || old == nil || !types.IdenticalStrict(s.typ, old)) {
				return false
			}
		}
	}
	m.sends[s] = ops
	return true
}

// Count all occurrences, including aliases hidden in other expressions.
// The only permitted occurrences are the declaration, its assignment,
// complete sends and direct receive declarations. Consequently a sender
// cannot be introduced through an alias, an argument or a select arm.
func (m *messageShape) infer(pkg *ir.Package, ch *ir.Name) bool {
	match := func(n ir.Node) bool {
		x, ok := n.(*ir.Name)
		return ok && x.Canonical() == ch
	}
	m.sends = make(map[*ir.SendStmt][]messageOperand)
	m.receives = make(map[*ir.AssignStmt]bool)
	for _, fn := range pkg.Funcs {
		if fn != ch.Curfn && !capturesLocal(fn, ch) {
			continue
		}
		var count func(ir.Node) bool
		count = func(n ir.Node) bool {
			if match(n) {
				m.refs++
			}
			return ir.DoChildrenWithHidden(n, count)
		}
		count(fn)
		ok := true
		new(lexicalScope).walk(fn.Body, func(n ir.Node, _ *lexicalScope) {
			switch n := n.(type) {
			case *ir.SendStmt:
				if match(n.Chan) && !m.send(n) {
					ok = false
				}
			case *ir.AssignStmt:
				recv, ok := n.Y.(*ir.UnaryExpr)
				if ok && recv.Op() == ir.ORECV && len(recv.Init()) == 0 && match(recv.X) {
					if dst := recordLocal(fn, n); dst != nil && n.Def && dst.Defn == n && recordDecl(n, dst) && types.IdenticalStrict(dst.Type(), m.elem) {
						m.receives[n] = true
					}
				}
			}
		})
		if !ok {
			return false
		}
	}
	if m.refs != 2+len(m.sends)+len(m.receives) || len(m.sends) == 0 || len(m.receives) == 0 {
		return false
	}
	var fields []*types.Field
	for i, s := range m.slots {
		if s.typ != nil {
			m.slots[i].index = len(fields)
			fields = append(fields, types.NewField(ch.Pos(), typecheck.LookupNum("value", i), s.typ))
		}
	}
	if len(fields) == 0 {
		return false
	}
	if len(fields) == 1 && wordValue(fields[0].Type) {
		m.payload = fields[0].Type
	} else {
		m.payload = types.NewPtr(types.NewStruct(fields))
	}
	return true
}

func (m *messageShape) pack(fn *ir.Func, s *ir.SendStmt) ir.Nodes {
	pos := s.Pos()
	if !m.payload.IsPtr() {
		for _, op := range m.sends[s] {
			if m.slots[op.field].typ != nil {
				s.Value = op.expr
				return ir.Nodes{s}
			}
		}
		s.Value = typecheck.Expr(ir.NewZero(pos, m.payload))
		return ir.Nodes{s}
	}
	// Keep the operands in one composite literal. Splitting this into
	// individual stores could read an earlier field before a later call
	// has finished mutating it, unlike the ordinary Go order pass.
	row := m.payload.Elem()
	var elts ir.Nodes
	for _, op := range m.sends[s] {
		slot := m.slots[op.field]
		if slot.typ == nil {
			continue
		}
		key := ir.NewStructKeyExpr(pos, row.Field(slot.index), op.expr)
		key.SetTypecheck(1)
		elts = append(elts, key)
	}
	lit := ir.NewCompLitExpr(pos, ir.OSTRUCTLIT, row, elts)
	lit.SetTypecheck(1)
	p, bind := bindValue(fn, pos, typecheck.Expr(ir.NewUnaryExpr(pos, ir.ONEW, ir.TypeNode(row))))
	store := typecheck.Stmt(ir.NewAssignStmt(pos, ir.NewStarExpr(pos, p), lit))
	s.Value = p
	return ir.Nodes{bind, store, s}
}

func (s messageSlot) read(pos src.XPos, p *ir.Name, t *types.Type) ir.Node {
	if s.typ == nil {
		return ir.NewNilExpr(pos, t)
	}
	var value ir.Node = p
	if p.Type().IsPtr() {
		value = typecheck.DotField(pos, p, s.index)
	}
	if s.box == nil {
		return value
	}
	conv := ir.Copy(s.box).(*ir.ConvExpr)
	conv.X = value
	return conv
}

func (m *messageShape) unpack(fn *ir.Func, as *ir.AssignStmt) ir.Nodes {
	pos := as.Pos()
	as.Y.SetType(m.payload)
	p, bind := bindValue(fn, pos, as.Y)
	if m.fields == nil {
		as.Y = m.slots[0].read(pos, p, m.elem)
	} else {
		var elts ir.Nodes
		for i, f := range m.fields {
			key := ir.NewStructKeyExpr(pos, f, m.slots[i].read(pos, p, f.Type))
			key.SetTypecheck(1)
			elts = append(elts, key)
		}
		as.Y = ir.NewCompLitExpr(pos, ir.OSTRUCTLIT, m.elem, elts)
		as.Y.SetTypecheck(1)
	}
	return ir.Nodes{bind, as}
}

// Preserve direct word channels and explicit transfers of owners.
// Wider value copies and closed sets of interface transmissions can
// use that same protocol after choosing a concrete representation.
func lowerValueChannels(pkg *ir.Package, fn *ir.Func) {
	for _, n := range fn.Body {
		as, ok := n.(*ir.AssignStmt)
		if !ok || !as.Def || as.Y == nil || as.Y.Op() != ir.OMAKECHAN {
			continue
		}
		ch := channelLocal(fn, as.X)
		if ch == nil || ch.Defn != as || !recordDecl(as, ch) || ch.Type().Sym() != nil || ch.Type().ChanDir() != types.Cboth {
			continue
		}
		m := messageShape{elem: ch.Type().Elem()}
		if m.elem.IsStruct() && m.elem.HasPointers() {
			m.fields = m.elem.Fields()
			if !slices.ContainsFunc(m.fields, func(f *types.Field) bool { return f.Type.IsInterface() }) ||
				slices.ContainsFunc(m.fields, func(f *types.Field) bool {
					return f.Sym == nil || f.Sym.IsBlank() || !f.Type.IsInterface() && !packageField(f.Type)
				}) {
				continue
			}
		} else if !m.elem.IsInterface() && (wordValue(m.elem) || !packageField(m.elem)) {
			continue
		}
		if !m.infer(pkg, ch) {
			continue
		}
		t := types.NewChan(m.payload, types.Cboth)
		ch.SetType(t)
		as.Y.SetType(t)
		for _, f := range pkg.Funcs {
			if f != fn && !capturesLocal(f, ch) {
				continue
			}
			for _, v := range f.ClosureVars {
				if v.Canonical() == ch {
					v.SetType(t)
				}
			}
			ir.WithFunc(f, func() {
				rewriteStatements(f, func(n ir.Node) ir.Nodes {
					switch n := n.(type) {
					case *ir.SendStmt:
						if _, ok := m.sends[n]; ok {
							return m.pack(f, n)
						}
					case *ir.AssignStmt:
						if m.receives[n] {
							return m.unpack(f, n)
						}
					}
					return nil
				})
			})
		}
	}
}
