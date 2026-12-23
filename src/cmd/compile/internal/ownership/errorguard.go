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

type errorGuards struct {
	errorPlan
	matches errorMatches
	fn      *ir.Func

	calls    map[*ir.CallExpr]bool
	locals   map[*ir.Name]errorBinding
	present  map[ir.Node]bool
	identity map[*ir.BinaryExpr]errorIdentityProof
}

type errorIdentityProof struct{ left, right *valueProof }

// Prove receiver presence and comparison safety on the same graph
// before splitting errors into message and tag slots. A nil test or a
// match against a non-nil error can establish presence. A later store
// kills the proof, including a tuple store on a loop backedge.
func (g *errorGuards) proveUses() {
	if len(g.locals) == 0 {
		return
	}
	var reads presenceReads
	var equal map[ir.Node]*flowPoint
	ir.VisitList(g.fn.Body, func(n ir.Node) {
		switch v := n.(type) {
		case *ir.CallExpr:
			if x := errorReceiver(v); g.locals[x].tag != nil {
				reads = append(reads, presenceRead{v, x})
			}
		case *ir.BinaryExpr:
			if _, match := g.matches[v]; match || len(v.Init()) != 0 || v.Op() != ir.OEQ && v.Op() != ir.ONE {
				return
			}
			x, _ := v.X.(*ir.Name)
			y, _ := v.Y.(*ir.Name)
			// Two direct constructors retain their distinct local
			// identities in lowerMessageUses. A comparison involving a
			// mutable slot needs a reaching-value proof instead.
			xt, yt := g.locals[x].tag, g.locals[y].tag
			if xt != nil && (yt != nil || messageLocal(y) != nil) || yt != nil && messageLocal(x) != nil {
				if equal == nil {
					equal = make(map[ir.Node]*flowPoint)
				}
				equal[v] = nil
			}
		}
	})
	if len(reads) == 0 && len(equal) == 0 {
		return
	}
	var values valueFlow
	r := values.region(g.fn, equal, func(graph *flowGraph) *flowPoint {
		reads.attach(graph)
		return graph.list(g.fn.Body, new(flowPoint), flowTargets{})
	})
	if r == nil {
		return
	}
	if len(equal) != 0 {
		g.proveIdentities(r, equal)
	}
	f, entry := r.flow, r.entry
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

// Fresh errors share a category tag, never an identity. Equality of
// tags is conclusive if either operand is always nil or a sentinel.
// Trace copies to the value read at the copy, including loop backedges.
func (g *errorGuards) proveIdentities(r *reachingValues, equal map[ir.Node]*flowPoint) {
	r.positions = r.flow.writePositions(r.entry, func(x *ir.Name) bool { return x.Type() == types.ErrorType })
	g.identity = make(map[*ir.BinaryExpr]errorIdentityProof, len(equal))
	for n, p := range equal {
		if p == nil {
			continue
		}
		v := n.(*ir.BinaryExpr)
		prove := func(x ir.Node) *valueProof {
			return r.require(r.need(p, x.(*ir.Name), valueGoal{staticError: true}))
		}
		g.identity[v] = errorIdentityProof{prove(v.X), prove(v.Y)}
	}
	r.solve()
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
		switch g.limited[x] {
		case ir.ErrorMatch:
			reject(v, "cannot read the message of a projected error")
			return v
		case ir.ErrorPresence:
			reject(v, "cannot read the message of a presence-only error")
			return v
		}
		if g.present[v] {
			return g.locals[x].text
		}
		if fact, ok := typecheck.Target.OwnershipSentinels[x]; ok {
			return ir.NewBasicLit(v.Pos(), v.Type(), constant.MakeString(fact.Text))
		}
	case *ir.BinaryExpr:
		if test := g.compareCall(v); test != nil {
			return test
		}
		if proof, ok := g.identity[v]; ok {
			if g.limited[v.X] == ir.ErrorPresence || g.limited[v.Y] == ir.ErrorPresence {
				reject(v, "presence-only error can only be compared to nil")
				return v
			}
			if proof.left.failed && proof.right.failed {
				reject(v, "cannot compare error identities when both values may be freshly created")
				return v
			}
			tag := func(n ir.Node) ir.Node {
				if t := g.locals[n.(*ir.Name)].tag; t != nil {
					return t
				}
				// A direct constructor has no separate tag slot.
				return ir.NewString(n.Pos(), freshErrorTag)
			}
			return typecheck.Conv(typecheck.Expr(ir.NewBinaryExpr(v.Pos(), v.Op(), tag(v.X), tag(v.Y))), v.Type())
		}
		if x, tag, _ := errorTest(v); x != nil {
			if g.limited[x] == ir.ErrorPresence && (tag != "" || len(g.matches[v]) != 0) {
				reject(v, "presence-only error can only be compared to nil")
				return v
			}
			if g.locals[x].tag != nil {
				return g.matchError(v, x, tag)
			}
			if _, ok := sentinelName(x); ok {
				match := sentinelTag(x) == tag || slices.Contains(g.matches[v], sentinelTag(x))
				return ir.NewBasicLit(v.Pos(), v.Type(), constant.MakeBool(match == (v.Op() == ir.OEQ)))
			}
		}
	case *ir.ReturnStmt:
		if g.changed[g.fn] && len(v.Results) > 0 {
			if g.limited[g.fn] == ir.ErrorMatch {
				last := v.Results[len(v.Results)-1]
				if cause, ok := g.records[last]; ok {
					return g.wrapError(v, cause)
				}
			}
			v.Results = g.expand(v, v.Results)
		}
	case *ir.AssignStmt, *ir.AssignListStmt:
		if dst, values := errorWrite(n); g.locals[dst].text != nil {
			n = g.assignError(n, g.locals[dst], values)
		} else if as, ok := n.(*ir.AssignListStmt); ok && g.parallelCopies(as) {
			n = typecheck.Stmt(as)
		} else if x, call := errorAssignment(n); g.locals[x].text != nil {
			b := g.locals[x]
			n = g.bindError(n, x, b, call)
		}
	}
	ir.EditChildren(n, g.edit)
	return n
}

// A local error and a static message can be read without running
// user code. Keep their message and identity together at every store.
func (g *errorGuards) errorPair(at, last ir.Node) (ir.Node, ir.Node) {
	if _, ok := g.records[last]; ok && at.Op() == ir.ORETURN && g.limited[g.fn] == ir.ErrorPresence {
		// The text slot is dead. Only the nonempty tag is observable.
		return ir.NewString(at.Pos(), ""), ir.NewString(at.Pos(), freshErrorTag)
	}
	if staticMessage(last) {
		var text ir.Node = ir.NewString(at.Pos(), "")
		tag := ""
		if x, ok := sentinelName(last); ok {
			text = ir.NewString(at.Pos(), typecheck.Target.OwnershipSentinels[x].Text)
			tag = sentinelTag(x)
		} else if name, id := constantError(last); id != "" {
			text = ir.NewString(at.Pos(), name)
			tag = id
		} else if msg := messageCall(last); msg != nil {
			text = msg.Args[0]
			tag = freshErrorTag
		}
		return text, ir.NewString(at.Pos(), tag)
	}
	if x, ok := last.(*ir.Name); ok {
		b := g.locals[x]
		if b.text != nil {
			return b.text, b.tag
		}
	}
	return nil, nil
}

func (g *errorGuards) expand(at ir.Node, values ir.Nodes) ir.Nodes {
	n := len(values) - 1
	last := values[n]
	if text, tag := g.errorPair(at, last); text != nil {
		return append(values[:n], text, tag)
	}
	call := forwardedCall(values)
	if !directErrorCall(call) || !g.changed[errorTarget(call)] || len(values)+1 != errorTarget(call).Type().NumResults() {
		reject(at, "cannot verify forwarded error result")
		return values
	}
	g.calls[call] = true
	return checkedErrorValues(g.fn, call)
}
