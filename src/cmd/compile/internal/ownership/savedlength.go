// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// savedLength recognizes the relation n == len(s) at the definition
// of n. The path to the use is checked after lowering.
func savedLength(fn *ir.Func, as *ir.AssignStmt) *ir.Name {
	x := prefixTarget(as)
	if x == nil || !view(x.Type()) || x.Class != ir.PAUTO || x.Curfn != fn || x.Addrtaken() || x.IsClosureVar() {
		return nil
	}
	v := as.Y.(*ir.SliceExpr)
	if as.Def || len(as.Init()) != 0 || len(v.Init()) != 0 || !types.Identical(x.Type(), v.Type()) ||
		v.Op() != ir.OSLICE || v.Max != nil || v.Low != nil && !integerLiteral(v.Low, 0) {
		return nil
	}
	n, ok := v.High.(*ir.Name)
	if !ok || n.Class != ir.PAUTO || n.Curfn != fn || n.IsClosureVar() || n.Addrtaken() {
		return nil
	}
	save, ok := n.Defn.(*ir.AssignStmt)
	if !ok || save.X != n || !save.Def {
		return nil
	}
	length, ok := save.Y.(*ir.UnaryExpr)
	if !ok || length.Op() != ir.OLEN || length.X != x || len(length.Init()) != 0 {
		return nil
	}
	return n
}

// Reconstruct the relation on the current graph. The capacity check
// runs before lowering. Replay it on the lowered graph, including loop
// posts and unwind edges, before suppressing a bounds check.
func savedPrefixes(fn *ir.Func) map[*ir.AssignStmt]bool {
	valid := make(map[*ir.AssignStmt]bool)
	g := newForwardGraph()
	f := g.forward
	var captured ir.NameSet
	f.events = make(map[ir.Node]*flowPoint)
	ir.VisitList(fn.Body, func(n ir.Node) {
		// The graph does not contain stores in a closure body.
		if lit, ok := n.(*ir.ClosureExpr); ok {
			for _, v := range lit.Func.ClosureVars {
				captured.Add(v.Canonical())
			}
		}
		if as, ok := n.(*ir.AssignStmt); ok && savedLength(fn, as) != nil {
			f.events[as] = nil
		}
	})
	entry := g.list(fn.Body, new(flowPoint), flowTargets{})
	if !g.valid {
		return valid
	}
	var writes ir.ReassignOracle
	writes.Init(fn)
	for stmt, at := range f.events {
		as := stmt.(*ir.AssignStmt)
		n := savedLength(fn, as)
		p := prefixTarget(as)
		if at != nil && f.stmt[at] == as && !captured.Has(p) && !writes.Reassigned(n) &&
			f.preservesLength(entry, at, n.Defn, p, n) {
			valid[as] = true
		}
	}
	return valid
}

func (c *checker) verifySavedLengths() {
	valid := savedPrefixes(c.fn)
	for as := range c.savedLengths {
		if !valid[as] {
			reject(as, "slice truncation requires a stable length and a prefix on every path")
			return
		}
		// Publish only after replaying the proof on the lowered graph.
		// A restored length cannot observe spare backing storage.
		c.lengthWindows[as.Y.(*ir.SliceExpr)] = prefixTarget(as)
	}
}

// A comparison with a saved length can guard a cursor advance only
// while the snapshot is immutable and every path still has at least
// that many bytes. In particular a previous iteration can shorten s.
func (f *forwardFlow) savedLengthBounds(entry, site *flowPoint, cmp *ir.BinaryExpr, s *ir.Name) (yes, no int64) {
	v, op, k := limitOperands(cmp)
	n, ok := v.(*ir.Name)
	if !ok || k < 0 || n.Class != ir.PAUTO || n.Curfn != s.Curfn || n.Addrtaken() || n.IsClosureVar() || ir.Reassigned(n) {
		return 0, 0
	}
	as, ok := n.Defn.(*ir.AssignStmt)
	if !ok || as.X != n || !as.Def || !currentLength(as.Y, s) || !f.preservesLength(entry, site, as, s, nil) {
		return 0, 0
	}
	_, yes, no = lengthLimit(s, op, k)
	return yes, no
}
