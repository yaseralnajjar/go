// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// A loop may retry a publication indefinitely. A fresh replacement
// passed directly to CompareAndSwap has no alias outside the operation.
// Failure discards it. If success cannot lead back to the same call,
// the entire loop needs only one identity for that replacement.
//
// Analyse the outermost unnumbered loop, including all nested loops.
// In particular, leaving an inner retry loop does not suffice if an
// outer backedge can return to it. Numbered ranges outside this region
// already reserve separate identities for each iteration.
func (p *publicationPlan) singleCommits(loop *ir.ForStmt) []ir.Node {
	var calls []*ir.CallExpr
	sites := make(map[ir.Node]*flowPoint)
	ir.Visit(loop, func(n ir.Node) {
		call, ok := n.(*ir.CallExpr)
		if !ok {
			return
		}
		op := p.ops[call]
		if op == nil || op.method != "CompareAndSwap" || op.inputs[1].slot != nil {
			return
		}
		if _, needed := p.ids[op.inputs[1].source]; needed {
			calls = append(calls, call)
			sites[call] = nil
		}
	})
	if len(calls) == 0 {
		return nil
	}

	g := newForwardGraph()
	f := g.forward
	f.events = sites
	entry := g.stmt(loop, new(flowPoint), flowTargets{})
	if !g.valid {
		return nil
	}
	// An edge belongs to a cycle exactly when its endpoints are
	// in the same strongly connected component.
	component := make(map[*flowPoint]*flowPoint)
	visitComponents([]*flowPoint{entry}, f.next, func(pt *flowPoint) *flowPoint { return pt }, func(group []*flowPoint, _ bool) {
		for _, pt := range group {
			component[pt] = group[0]
		}
	})
	var fresh []ir.Node
	for _, call := range calls {
		at := sites[call]
		edges := f.next[at]
		if f.predicate[at] != call || len(edges) != 2 {
			continue
		}
		// condition puts the true successor first, including through
		// negations and short-circuit expressions.
		if component[at] != nil && component[at] != component[edges[0]] {
			fresh = append(fresh, p.ops[call].inputs[1].source)
		}
	}
	return fresh
}
