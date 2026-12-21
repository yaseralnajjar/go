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

// Non-nil facts are local to their control-flow edge. A later write
// invalidates a fact before the next read. A reference count lets
// nested guards independently prove the same binding.
type errorGuards struct {
	matches errorMatches
	fn      *ir.Func
	mutable map[*ir.Name]bool
	changed map[*ir.Func]bool
	calls   map[*ir.CallExpr]bool
	locals  map[*ir.Name]errorBinding
	present map[*ir.Name]int
}

// Do not extend a presence proof through a write, including one
// on a loop backedge. Inspect the original IR before lowering each
// write to separate message and tag slots.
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
	if x, _, nonNil := errorTest(n); x != nil && g.locals[x].tag != nil {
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

func (g *errorGuards) branch(v *ir.IfStmt) []*ir.Name {
	g.block(v.Init())
	cond, yes, no := g.condition(v.Cond)
	v.Cond = cond
	yes = g.scope(v.Body, yes)
	no = g.scope(v.Else, no)
	if exitsArm(v.Body) {
		return no
	}
	if exitsArm(v.Else) {
		return yes
	}
	return nil
}

func (g *errorGuards) edit(n ir.Node) ir.Node {
	switch v := n.(type) {
	case *ir.UnaryExpr:
		// The unwind protocol admits only a nil test on recover.
		// A sentinel is always non-nil (even with empty text), and
		// its read has no effects. Keep the panic and its initializer
		// intact so the usual handler and cleanup checks still apply.
		if v.Op() == ir.OPANIC {
			if conv, ok := v.X.(*ir.ConvExpr); ok && conv.Op() == ir.OCONVIFACE && len(conv.Init()) == 0 {
				if x, ok := sentinelName(conv.X); ok && len(x.Init()) == 0 {
					text := typecheck.Target.OwnershipSentinels[x].Text
					v.X = typecheck.Conv(ir.NewString(v.Pos(), text), conv.Type())
				}
			}
		}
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
		x := errorReceiver(v)
		if g.present[x] > 0 {
			return g.locals[x].text
		}
		if fact, ok := typecheck.Target.OwnershipSentinels[x]; ok {
			return ir.NewBasicLit(v.Pos(), v.Type(), constant.MakeString(fact.Text))
		}
	case *ir.BinaryExpr:
		if x, tag, _ := errorTest(v); x != nil {
			if local := g.locals[x].tag; local != nil {
				test := typecheck.Expr(ir.NewBinaryExpr(v.Pos(), v.Op(), local, ir.NewString(v.Pos(), tag)))
				for _, extra := range g.matches[v] {
					also := ir.NewBinaryExpr(v.Pos(), ir.OEQ, local, ir.NewString(v.Pos(), extra))
					test = typecheck.Expr(ir.NewLogicalExpr(v.Pos(), ir.OOROR, test, also))
				}
				return typecheck.Conv(test, v.Type())
			}
			if _, ok := sentinelName(x); ok {
				match := sentinelTag(x) == tag || slices.Contains(g.matches[v], sentinelTag(x))
				return ir.NewBasicLit(v.Pos(), v.Type(), constant.MakeBool(match == (v.Op() == ir.OEQ)))
			}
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
			n = g.bindError(n, x, b, call)
		}
	}
	ir.EditChildren(n, g.edit)
	return n
}

func (g *errorGuards) expand(at ir.Node, values ir.Nodes) ir.Nodes {
	n := len(values) - 1
	last := values[n]
	if staticMessage(last) {
		var text ir.Node = ir.NewString(at.Pos(), "")
		tag := ""
		if x, ok := sentinelName(last); ok {
			text = ir.NewString(at.Pos(), typecheck.Target.OwnershipSentinels[x].Text)
			tag = sentinelTag(x)
		} else if msg := messageCall(last); msg != nil {
			text = msg.Args[0]
			tag = freshErrorTag
		}
		return append(values[:n], text, ir.NewString(at.Pos(), tag))
	}
	if x, ok := last.(*ir.Name); ok {
		b := g.locals[x]
		if b.text != nil {
			return append(values[:n], b.text, b.tag)
		}
	}
	call := forwardedCall(values)
	if !directErrorCall(call) || !g.changed[errorTarget(call)] || len(values)+1 != errorTarget(call).Type().NumResults() {
		reject(at, "cannot verify forwarded error result")
		return values
	}
	g.calls[call] = true
	return checkedErrorValues(g.fn, call)
}
