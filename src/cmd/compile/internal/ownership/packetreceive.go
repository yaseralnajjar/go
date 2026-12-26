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

// The array view must be created only after a successful transfer.
// A range and a select bind at the head of the receiving body. A
// two-result receive must first exclude the closed-channel path.
type packetInput struct {
	forward bool // keep the original header until the next send
	def     ir.Node
	body    *ir.Nodes
	after   ir.Node
	recv    *ir.UnaryExpr // nil for range
	pair    *ir.ConvExpr  // temporary pointer in a two-result assignment
}

// Use the same binding sites for layout selection and packet lowering.
// A fixed array can replace a slice header only when the receiver has
// a declaration and a point at which to construct its view.
type packetBindings struct {
	producers map[*ir.Name]*ir.Nodes
	receive   func(ch *ir.Name, def ir.Node, fresh bool, dst ir.Node, in *packetInput)
}

func (p *packetPlan) receivers(fn *ir.Func) {
	b := packetBindings{producers: p.producers, receive: func(ch *ir.Name, def ir.Node, fresh bool, dst ir.Node, in *packetInput) {
		p.receive(fn, ch, def, fresh, dst, in)
	}}
	ir.Visit(fn, b.visit)
}

func (b packetBindings) visit(n ir.Node) {
	switch stmt := n.(type) {
	case *ir.RangeStmt:
		if ch, ok := stmt.X.(*ir.Name); ok && ch.Type().IsChan() {
			b.receive(ch, stmt, stmt.Def, stmt.Key, &packetInput{body: &stmt.Body})
		}
	case *ir.CommClause:
		as, ok := stmt.Comm.(*ir.AssignListStmt)
		if !ok || as.Op() != ir.OSELRECV2 || len(as.Rhs) != 1 || len(as.Lhs) != 2 || !ir.IsBlank(as.Lhs[1]) {
			break
		}
		if recv, ok := as.Rhs[0].(*ir.UnaryExpr); ok && recv.Op() == ir.ORECV {
			ch, _ := recv.X.(*ir.Name)
			b.receive(ch, as, as.Def, as.Lhs[0], &packetInput{body: &stmt.Body, recv: recv})
		}
	}
	statementLists(n, func(body *ir.Nodes) { b.receiveList(n, body) })
}

func (b packetBindings) receiveList(parent ir.Node, body *ir.Nodes) {
	for i, node := range *body {
		switch as := node.(type) {
		case *ir.AssignStmt:
			if x, ok := as.X.(*ir.Name); ok && b.producers != nil && x.Defn == as && as.Y != nil && as.Y.Op() == ir.OMAKESLICE {
				b.producers[x] = body
			}
			if recv, ok := as.Y.(*ir.UnaryExpr); ok && recv.Op() == ir.ORECV {
				ch, _ := recv.X.(*ir.Name)
				b.receive(ch, as, as.Def, as.X, &packetInput{body: body, after: as, recv: recv})
			}
		case *ir.AssignListStmt:
			if i+1 >= len(*body) {
				continue
			}
			cond, ok := (*body)[i+1].(*ir.IfStmt)
			if !ok || len(cond.Init()) != 0 {
				continue
			}
			var comm ir.Node
			if cc, ok := parent.(*ir.CommClause); ok && i == 0 && cc.Comm != nil && cc.Comm.Op() == ir.OSELRECV2 {
				comm = cc.Comm
			}
			recv := typedReceivePair(as, comm)
			if recv == nil {
				continue
			}
			ch, _ := recv.X.(*ir.Name)
			in := &packetInput{recv: recv, pair: as.Rhs[0].(*ir.ConvExpr)}
			if cond.Cond == as.Lhs[1] {
				in.body = &cond.Body
			} else if test, ok := cond.Cond.(*ir.UnaryExpr); ok && test.Op() == ir.ONOT && test.X == as.Lhs[1] && len(cond.Else) == 0 && exitsArm(cond.Body) {
				in.body, in.after = body, cond
			} else {
				continue
			}
			b.receive(ch, as, as.Def, as.Lhs[0], in)
		}
	}
}

// Type checking converts a one-result select assignment to p, _ = <-ch,
// leaving Defn attached to the original assignment. Verify both forms
// against the same declaration and the same receive.
func (in *packetInput) defines(x *ir.Name) bool {
	if in.def.Op() != ir.OSELRECV2 {
		return x.Defn == in.def
	}
	return selectDefinition(x, in.def, in.recv) != nil
}

func selectDefinition(x *ir.Name, comm ir.Node, recv *ir.UnaryExpr) *ir.AssignStmt {
	as, ok := x.Defn.(*ir.AssignStmt)
	if ok && as.Def && as.X == x && as.Y == recv && recordDecl(as, x) && len(comm.Init()) == 1 && as.Init()[0] == comm.Init()[0] {
		return as
	}
	return nil
}

func (p *packetPlan) receive(fn *ir.Func, ch *ir.Name, def ir.Node, fresh bool, dst ir.Node, in *packetInput) {
	layout := p.channels[ch]
	if layout == nil {
		return
	}
	in.def = def
	x, ok := dst.(*ir.Name)
	if !ok || (!p.workers[fn] && !p.outputs[ch]) || !fresh || ir.IsBlank(x) || !in.defines(x) ||
		x.Curfn != fn || x.Class != ir.PAUTO || x.AutoTemp() || x.Addrtaken() || x.IsClosureVar() ||
		!types.Identical(x.Type(), ch.Type().Elem()) || p.owners[x] != nil {
		reject(def, "packet receive requires a fresh variable at a receiving endpoint")
		return
	}
	if in.recv != nil {
		if len(in.recv.Init()) != 0 || !types.Identical(in.recv.Type(), x.Type()) || p.receives[in.recv] {
			reject(def, "invalid packet receive")
			return
		}
		p.receives[in.recv] = true
	}
	p.inputs[x], p.owners[x] = in, layout
}

func (p *packetPlan) lowerInput(fn *ir.Func, x *ir.Name, in *packetInput) {
	layout := p.owners[x]
	x.SetType(layout.ptr)
	if in.recv != nil {
		in.recv.SetType(layout.ptr)
	}
	if in.pair != nil {
		in.pair.SetType(layout.ptr)
		in.pair.X.SetType(layout.ptr)
	}
	if !in.forward || layout.factory == nil {
		p.insertHeader(fn, x, in.body, in.after)
	}
}

// A sender borrows at the allocation. A receiver borrows only on
// the success edge, where the channel's obligation has been acquired.
func (p *packetPlan) insertHeader(fn *ir.Func, x *ir.Name, body *ir.Nodes, after ir.Node) {
	if body == nil {
		reject(x, "slice transfer requires a declaration in a lexical block")
		return
	}
	at := 0
	if after != nil {
		at = slices.Index(*body, after) + 1
		if at == 0 {
			reject(x, "missing packet binding")
			return
		}
	}
	layout := p.owners[x]
	s := layout.slice(x.Pos(), x)
	as := ir.NewAssignStmt(x.Pos(), nil, s)
	p.headers[x] = bindOwnerSlot(fn, as, s.Type())
	p.bindings[as] = packetView{owner: x, layout: layout, input: p.inputs[x]}
	*body = slices.Insert(*body, at, ir.Node(typecheck.Stmt(as)))
}

func (c *checker) packetReady(v packetView) bool {
	in := v.input
	if in == nil || c.live[v.owner] <= 0 {
		return false
	}
	if in.recv == nil {
		return c.rangeReceive != nil && v.owner.Defn == c.rangeReceive && c.live[v.owner] == c.depth
	}
	return in.recv.Type() == v.layout.ptr && (c.live[v.owner] == c.depth || in.pair != nil && c.live[v.owner]+1 == c.depth)
}
