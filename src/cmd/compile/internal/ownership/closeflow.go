// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmp"
	"maps"
	"slices"

	"cmd/compile/internal/ir"
)

// A channel handle can occur at several launch sites. Analyze its
// immutable uses once, before the checker rewrites any communications.
type channelFlows map[*ir.Func]map[*ir.Name]*channelUse

type channelUse struct {
	closer   closeSite
	sends    bool
	lastOpen int // one past the last top-level statement needing an open handle
	invalid  bool

	deferred bool
	open     []ir.Node // operations requiring an open handle, including close
}

func (flows channelFlows) lookup(fn *ir.Func, ch *ir.Name) *channelUse {
	uses := flows[fn]
	if uses == nil {
		uses = channelUses(fn)
		flows[fn] = uses
	}
	if use := uses[ch]; use != nil {
		return use
	}
	return &channelUse{}
}

func channelUses(fn *ir.Func) map[*ir.Name]*channelUse {
	uses := make(map[*ir.Name]*channelUse)
	guarded := make(map[*ir.UnaryExpr]bool)
	var index int
	var visit func(ir.Node, ir.Node)
	visit = func(n, parent ir.Node) {
		var handle ir.Node
		switch op := n.(type) {
		case *ir.SendStmt:
			handle = op.Chan
		case *ir.UnaryExpr:
			switch op.Op() {
			case ir.OCLOSE:
				handle = op.X
			case ir.ORECV:
				// A receive used as a statement can lack a result type.
				// Ownership depends on the element sent over the channel.
				if op.X.Type().Elem().IsPtr() && !guarded[op] && !discardedReceive(op, parent) {
					handle = op.X
				}
			}
		case *ir.AssignListStmt:
			if recv := optionalReceive(op); recv != nil {
				guarded[recv] = true
			}
		case *ir.CommClause:
			if pair := selectedPair(op); pair != nil {
				guarded[receivePairSource(pair, op.Comm)] = true
			}
		}
		if ch, ok := handle.(*ir.Name); ok {
			u := uses[ch]
			if u == nil {
				u = new(channelUse)
				uses[ch] = u
			}
			u.open = append(u.open, n)
			u.lastOpen = index + 1
			switch n.Op() {
			case ir.OSEND:
				u.sends = true
			case ir.OCLOSE:
				if len(u.closer.calls) == 0 {
					u.closer.at = index
				}
				u.closer.calls = append(u.closer.calls, n.(*ir.UnaryExpr))
				if parent.Op() == ir.ODEFER {
					end, later := channelClose(fn.Body[index])
					u.deferred = true
					if !later || end != n {
						u.invalid = true
					}
				}
			}
		}
		ir.DoChildrenWithHidden(n, func(child ir.Node) bool {
			visit(child, n)
			return false
		})
	}
	for index = range fn.Body {
		visit(fn.Body[index], fn)
	}
	checkClosePaths(fn, uses)
	return uses
}

// A discarded receive never exposes a possibly nil owner to user code.
func discardedReceive(recv *ir.UnaryExpr, parent ir.Node) bool {
	if len(recv.Init()) != 0 {
		return false
	}
	if statementSlot(parent, recv) != nil {
		return true
	}
	switch as := parent.(type) {
	case *ir.AssignStmt:
		return as.Y == recv && ir.IsBlank(as.X) && len(as.Init()) == 0
	case *ir.AssignListStmt:
		return as.Op() == ir.OSELRECV2 && len(as.Lhs) == 2 && ir.IsBlank(as.Lhs[0]) && ir.IsBlank(as.Lhs[1]) && len(as.Init()) == 0
	}
	return false
}

func checkClosePaths(fn *ir.Func, uses map[*ir.Name]*channelUse) {
	events := make(map[ir.Node]*flowPoint)
	for _, u := range uses {
		// A single function-scope deferred close runs after ordinary
		// operations. No other close may compete with it.
		if u.deferred {
			if len(u.closer.calls) != 1 {
				u.invalid = true
			}
		} else if len(u.closer.calls) != 0 {
			for _, op := range u.open {
				events[op] = nil
			}
		}
	}
	if len(events) == 0 {
		return
	}
	g := newForwardGraph()
	g.forward.events = events
	g.list(fn.Body, nil, flowTargets{})
	for ch, u := range uses {
		if u.deferred || len(u.closer.calls) == 0 {
			continue
		}
		for _, op := range u.open {
			p := events[op]
			if !g.valid || p == nil || op.Op() == ir.OCLOSE && g.forward.stmt[p] != op {
				u.invalid = true
				break
			}
			g.uses[ch] = append(g.uses[ch], p)
		}
		// Start at predecessors so only a nonempty path from a close
		// to an operation requiring an open handle conflicts. This
		// includes a loop back to the very same close.
		g.liveOut(ch, func(p *flowPoint) {
			if end, ok := g.forward.stmt[p].(*ir.UnaryExpr); ok && end.Op() == ir.OCLOSE && end.X == ch {
				u.invalid = true
			}
		})
	}
}

// childRequirements finds parent parameters whose descendants may
// send or consume an owner without testing for a closed channel.
// childTarget verifies that every launch passes these same handles
// in parameter order. A repeated launch has the same requirements.
//
// Visit leaves first. The checked descendant count strictly decreases
// along every edge, even when several paths reach the same worker.
// Do not grant a close right through a potentially repeated launch.
func (flows channelFlows) childRequirements(children map[*ir.Func]childLaunch, drains map[ir.Node]bool) (ir.NameSet, bool) {
	if len(children) == 0 {
		return nil, true
	}
	var required ir.NameSet
	for _, fn := range childOrder(children) {
		parent := children[fn]
		for _, edge := range parent.sites {
			target := edge.target.Func
			if children[target].count >= parent.count || !sameHandles(fn, target) {
				return nil, false
			}
			handles := workerHandles(fn)
			for i, param := range workerHandles(target) {
				src, _ := handles[i].Nname.(*ir.Name)
				dst, _ := param.Nname.(*ir.Name)
				end, ok := flows.workerEndpoint(target, param)
				if !ok || src == nil || len(end.closes) != 0 {
					return nil, false
				}
				if end.drain != nil {
					drains[end.drain] = true
				}
				if end.needsOpen || required.Has(dst) {
					required.Add(src)
				}
			}
		}
	}
	return required, true
}

// The descendant bound strictly decreases along every checked edge.
func childOrder(children map[*ir.Func]childLaunch) []*ir.Func {
	order := slices.Collect(maps.Keys(children))
	slices.SortFunc(order, func(a, b *ir.Func) int { return cmp.Compare(children[a].count, children[b].count) })
	return order
}
