// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// Non-nil facts are local to their control-flow edge. A later write
// invalidates a fact before the next read. A reference count lets
// nested guards independently prove the same binding.
type errorGuards struct {
	fn      *ir.Func
	mutable map[*ir.Name]bool
	changed map[*ir.Func]bool
	calls   map[*ir.CallExpr]bool
	locals  map[*ir.Name]errorBinding
	present map[*ir.Name]int
}

// Do not extend a presence proof through a write, including one
// on a loop backedge. Inspect the original IR before lowering each
// write to separate message and presence slots.
func (g *errorGuards) stable(facts []*ir.Name, body ir.Nodes) []*ir.Name {
	if len(g.mutable) == 0 {
		return facts
	}
	return slices.DeleteFunc(slices.Clone(facts), func(x *ir.Name) bool {
		return g.mutable[x] && writesIndices(body, x, nil)
	})
}

func (g *errorGuards) adjust(facts []*ir.Name, delta int) {
	for _, x := range facts {
		g.present[x] += delta
	}
}

func (g *errorGuards) block(list ir.Nodes) {
	g.scope(list, nil)
}

// Each scope owns its incoming facts and any it learns at a guard
// whose other arm exits. Retire facts before rewriting the statement
// that could invalidate them. An enclosing loop may reach that write
// before the first read on a subsequent iteration.
func (g *errorGuards) scope(list ir.Nodes, facts []*ir.Name) []*ir.Name {
	g.adjust(facts, 1)
	for i, n := range list {
		if len(g.mutable) != 0 {
			facts = slices.DeleteFunc(facts, func(x *ir.Name) bool {
				if !g.mutable[x] || !writesIndices(ir.Nodes{n}, x, nil) {
					return false
				}
				g.present[x]--
				return true
			})
		}
		if stmt, ok := n.(*ir.IfStmt); ok {
			extra := g.branch(stmt)
			g.adjust(extra, 1)
			facts = append(facts, extra...)
		} else {
			list[i] = g.edit(n)
		}
	}
	g.adjust(facts, -1)
	return facts
}

// Compute presence and rewrite in one traversal. On the true
// edge of a conjunction both operands held. On the false edge of
// a disjunction neither held. Do not infer the converse.
func (g *errorGuards) condition(n ir.Node) (ir.Node, []*ir.Name, []*ir.Name) {
	if x, nonNil := errorTest(n); x != nil && g.locals[x].present != nil {
		known := []*ir.Name{x}
		if nonNil {
			return g.edit(n), known, nil
		}
		return g.edit(n), nil, known
	}
	switch v := n.(type) {
	case *ir.UnaryExpr:
		if v.Op() == ir.ONOT {
			g.block(v.Init())
			x, yes, no := g.condition(v.X)
			v.X = x
			return v, no, yes
		}
	case *ir.LogicalExpr:
		g.block(v.Init())
		x, yes, no := g.condition(v.X)
		v.X = x
		guard := yes
		if v.Op() == ir.OOROR {
			guard = no
		}
		guard = g.stable(guard, ir.Nodes{v.Y})
		g.adjust(guard, 1)
		y, yTrue, yFalse := g.condition(v.Y)
		g.adjust(guard, -1)
		v.Y = y
		if v.Op() == ir.OANDAND {
			return v, append(guard, yTrue...), nil
		}
		return v, nil, append(guard, yFalse...)
	}
	return g.edit(n), nil, nil
}

func exitsErrorArm(body ir.Nodes) bool {
	if len(body) > 0 {
		switch body[len(body)-1].Op() {
		case ir.ORETURN, ir.OBREAK, ir.OCONTINUE:
			return true
		}
	}
	return false
}

func (g *errorGuards) branch(v *ir.IfStmt) []*ir.Name {
	g.block(v.Init())
	cond, yes, no := g.condition(v.Cond)
	v.Cond = cond
	yes = g.scope(v.Body, yes)
	no = g.scope(v.Else, no)
	if exitsErrorArm(v.Body) {
		return no
	}
	if exitsErrorArm(v.Else) {
		return yes
	}
	return nil
}

func (g *errorGuards) edit(n ir.Node) ir.Node {
	switch v := n.(type) {
	case *ir.BlockStmt:
		g.block(v.Init())
		g.block(v.List)
		return v
	case *ir.RangeStmt:
		g.block(v.Init())
		v.X = g.edit(v.X)
		if v.Key != nil {
			v.Key = g.edit(v.Key)
		}
		if v.Value != nil {
			v.Value = g.edit(v.Value)
		}
		g.block(v.Body)
		return v
	case *ir.ForStmt:
		g.block(v.Init())
		var facts []*ir.Name
		if v.Cond != nil {
			v.Cond, facts, _ = g.condition(v.Cond)
			facts = g.stable(facts, ir.Nodes{v})
		}
		g.adjust(facts, 1)
		g.block(v.Body)
		if v.Post != nil {
			v.Post = g.edit(v.Post)
		}
		g.adjust(facts, -1)
		return v
	case *ir.IfStmt:
		g.branch(v)
		return v
	case *ir.LogicalExpr:
		expr, _, _ := g.condition(v)
		return expr
	case *ir.CallExpr:
		if x := errorReceiver(v); g.present[x] > 0 {
			return g.locals[x].text
		}
	case *ir.BinaryExpr:
		if x, nonNil := errorTest(v); x != nil && g.locals[x].present != nil {
			var val ir.Node = g.locals[x].present
			if !nonNil {
				val = typecheck.Expr(ir.NewUnaryExpr(v.Pos(), ir.ONOT, val))
			}
			return typecheck.Conv(val, v.Type())
		}
	case *ir.ReturnStmt:
		if g.changed[g.fn] && len(v.Results) > 0 {
			v.Results = g.expand(v, v.Results)
		}
	case *ir.AssignStmt, *ir.AssignListStmt:
		if dst, values := errorWrite(n); g.locals[dst].text != nil {
			n = g.assignError(n, g.locals[dst], values)
		} else if x, call := errorAssignment(n); g.locals[x].text != nil {
			b := g.locals[x]
			n = bindError(g.fn, n, x, b, call)
		}
	}
	ir.EditChildren(n, g.edit)
	return n
}

func (g *errorGuards) expand(at ir.Node, values ir.Nodes) ir.Nodes {
	n := len(values) - 1
	last := values[n]
	if staticMessage(last) {
		msg := messageCall(last)
		var text ir.Node = ir.NewString(at.Pos(), "")
		if msg != nil {
			text = msg.Args[0]
		}
		return append(values[:n], text, ir.NewBool(at.Pos(), msg != nil))
	}
	if x, ok := last.(*ir.Name); ok {
		b := g.locals[x]
		if b.text != nil {
			return append(values[:n], b.text, b.present)
		}
	}
	call := forwardedCall(values)
	if !directErrorCall(call) || !g.changed[directTarget(call)] || len(values)+1 != call.Fun.Type().NumResults() {
		reject(at, "cannot verify forwarded error result")
		return values
	}
	g.calls[call] = true
	return checkedErrorValues(g.fn, call)
}
