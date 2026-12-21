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

type errorGuards struct {
	matches errorMatches
	fn      *ir.Func
	changed map[*ir.Func]bool
	calls   map[*ir.CallExpr]bool
	locals  map[*ir.Name]errorBinding
	present map[ir.Node]bool
}

// Prove the receiver is non-nil before splitting errors into message
// and tag slots. A nil comparison or a match against a non-nil error
// can establish presence. Any assignment on a path to the call kills
// that proof, including a tuple store on a loop backedge.
func (g *errorGuards) proveReceivers() {
	if len(g.locals) == 0 {
		return
	}
	var reads presenceReads
	ir.VisitList(g.fn.Body, func(n ir.Node) {
		if call, ok := n.(*ir.CallExpr); ok {
			if x := errorReceiver(call); g.locals[x].tag != nil {
				reads = append(reads, presenceRead{call, x})
			}
		}
	})
	if len(reads) == 0 {
		return
	}
	graph, entry := reads.graph(g.fn)
	if !graph.valid {
		return
	}
	f := graph.forward
	g.present = make(map[ir.Node]bool, len(reads))
	for _, r := range reads {
		points := f.presence.sites[r.site]
		if len(points) == 0 {
			continue
		}
		g.present[r.site] = true
		for _, p := range points {
			if !f.provesGuard(entry, p, r.name, func(test *ir.BinaryExpr, yes bool) bool {
				x, _, nonNil := errorTest(test)
				return x == r.name && nonNil == yes
			}) {
				delete(g.present, r.site)
				break
			}
		}
	}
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
	case *ir.CallExpr:
		x := errorReceiver(v)
		if g.present[v] {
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
