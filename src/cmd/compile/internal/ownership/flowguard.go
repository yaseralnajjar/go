// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"maps"

	"cmd/compile/internal/ir"
)

// A flowTest identifies one comparison whose outcome cannot change
// within this invocation. It contains no syntax or source positions:
// two occurrences must compare the same binding to the same value.
type flowTest struct {
	name  *ir.Name
	op    ir.Op
	value int64
}

// All occurrences of a decision share one interval of components.
// A path can traverse it in either direction during a lifetime check.
type guardSpan struct {
	count       int
	first, last int
}

type flowGuard struct {
	test  *guardSpan
	arm   int // opposite signs distinguish the two outcomes
	order int
	yes   *flowPoint // successor on which the canonical comparison holds
}

// guardTest puts a literal on the right and pairs complementary tests.
// No arithmetic is needed, even at the endpoints of the integer type.
func guardTest(cond ir.Node) (flowTest, bool) {
	if x, ok := cond.(*ir.Name); ok && x.Type().IsBoolean() {
		return flowTest{name: x}, true
	}
	cmp, ok := cond.(*ir.BinaryExpr)
	if !ok || len(cmp.Init()) != 0 {
		return flowTest{}, false
	}
	a, b, op := cmp.X, cmp.Y, cmp.Op()
	if a.Op() == ir.OLITERAL {
		a, b, op = b, a, commuteComparison(op)
	}
	x, ok := a.(*ir.Name)
	if !ok || b.Op() != ir.OLITERAL || len(b.Init()) != 0 {
		return flowTest{}, false
	}
	if x.Type().IsBoolean() && ir.IsConst(b, constant.Bool) && (op == ir.OEQ || op == ir.ONE) {
		return flowTest{name: x}, ir.BoolVal(b) == (op == ir.OEQ)
	}
	if !x.Type().IsInteger() || !ir.IsConst(b, constant.Int) {
		return flowTest{}, false
	}
	k, ok := constant.Int64Val(b.Val())
	if !ok {
		return flowTest{}, false
	}
	switch op {
	case ir.OEQ, ir.OLT, ir.OLE:
		return flowTest{x, op, k}, true
	case ir.ONE:
		return flowTest{x, ir.OEQ, k}, false
	case ir.OGE:
		return flowTest{x, ir.OLT, k}, false
	case ir.OGT:
		return flowTest{x, ir.OLE, k}, false
	}
	return flowTest{}, false
}

// guardedBody records only repeated decisions. A loop-local declaration
// can execute many times even if it is the sole definition in the IR.
// Restrict locals to definitions in the function's outer statement list.
func (g *flowGraph) guardedBody(fn *ir.Func, exit *flowPoint) *flowPoint {
	f := g.forward
	f.guards = make(map[*flowPoint]flowGuard)
	entry := g.list(fn.Body, exit, flowTargets{})
	if !g.valid || len(f.predicate) < 2 {
		return entry
	}
	var outer ir.NameSet
	for _, stmt := range fn.Body {
		directWrites(stmt, func(x *ir.Name) {
			if x.Defn == stmt && (stmt.Op() == ir.OAS || stmt.Op() == ir.OAS2 || stmt.Op() == ir.OAS2FUNC) {
				outer.Add(x)
			}
		})
	}
	writes := indexOracle(fn)
	spans := make(map[flowTest]*guardSpan)
	for p, cond := range f.predicate {
		next := f.next[p]
		if len(next) != 2 || next[0] == next[1] {
			continue
		}
		test, positive := guardTest(cond)
		x := test.name
		if x == nil || x.Curfn != fn || x.IsClosureVar() || x.Addrtaken() || x.AutoTemp() ||
			x.Class != ir.PPARAM && (x.Class != ir.PAUTO || !outer.Has(x)) {
			continue
		}
		yes := next[0]
		if !positive {
			yes = next[1]
		}
		span := spans[test]
		if span == nil {
			span = new(guardSpan)
			spans[test] = span
		}
		span.count++
		f.guards[p] = flowGuard{test: span, arm: len(f.guards) + 1, yes: yes}
	}
	for test, span := range spans {
		if span.count > 1 && writes().Reassigned(test.name) {
			span.count = 0
		}
	}
	for p, guard := range f.guards {
		if guard.test.count < 2 {
			delete(f.guards, p)
		}
	}
	f.orderGuards(entry)
	return entry
}

// Component numbers are monotone on every path, including through
// nested loops. Once outside a decision's interval no remaining test
// can use its fact. Keeping it would force every subsequent join to
// replay when a second predecessor loses that fact.
func (f *forwardFlow) orderGuards(entry *flowPoint) {
	if len(f.guards) == 0 {
		return
	}
	order := 0
	visitComponents([]*flowPoint{entry}, f.next, func(p *flowPoint) *flowPoint { return p }, func(part []*flowPoint, _ bool) {
		order++
		for _, p := range part {
			if guard, ok := f.guards[p]; ok {
				guard.order = order
				f.guards[p] = guard
				if guard.test.first == 0 {
					guard.test.first = order
				}
				guard.test.last = order
			}
		}
	})
}

// pathFacts are immutable. Forward propagation and backward demand both
// cross the same physical edge, in opposite directions. Never discard
// an edge unless it contradicts a fact on every represented path.
type pathFacts struct {
	arm   int
	known map[*guardSpan]bool
}

func (in pathFacts) edge(f *forwardFlow, from, to *flowPoint) (pathFacts, bool) {
	if len(f.guards) == 0 {
		return in, true
	}
	guard, ok := f.guards[from]
	if !ok {
		return in, true
	}
	yes := guard.yes == to
	in.arm = guard.arm
	if !yes {
		in.arm = -in.arm
	}
	if value, known := in.known[guard.test]; known {
		return in, value == yes
	}
	out := make(map[*guardSpan]bool)
	for test, value := range in.known {
		if test.first <= guard.order && guard.order <= test.last {
			out[test] = value
		}
	}
	out[guard.test] = yes
	return pathFacts{in.arm, out}, true
}

// Keep the most recent decision separate: the two ways to satisfy a
// short circuit can demand different bindings. For each arm and analysis
// state, intersect all earlier facts. Each revisit must lose at least
// one fact. The number of partitions is linear in the number of tests.
type guardedState[K comparable] struct {
	state K
	arm   int
}

type pathTable[K comparable] map[guardedState[K]]map[*guardSpan]bool

func (seen pathTable[K]) merge(state K, in pathFacts) (pathFacts, bool) {
	key := guardedState[K]{state, in.arm}
	old, ok := seen[key]
	if !ok {
		seen[key] = in.known
		return in, true
	}
	var common map[*guardSpan]bool
	for test, v := range old {
		if w, ok := in.known[test]; !ok || w != v {
			if common == nil {
				common = maps.Clone(old)
			}
			delete(common, test)
		}
	}
	if common == nil {
		return pathFacts{}, false
	}
	seen[key] = common
	return pathFacts{in.arm, common}, true
}
