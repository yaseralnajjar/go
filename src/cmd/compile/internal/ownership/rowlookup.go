// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A lookup lends a pointer into immutable storage or returns nil. It
// neither allocates a row nor extends the lifetime of a search key.
func rowLookupSignature(fn *ir.Func) bool {
	sig := fn.Type()
	if sig.Recv() != nil || sig.IsVariadic() || sig.HasShape() || fn.Wrapper() || fn.Sym().Linkname != "" ||
		sig.NumResults() != 1 || sig.Result(0).Sym != nil || !textRecord(sig.Result(0).Type) {
		return false
	}
	for _, f := range sig.Params() {
		if !copyValue(f.Type) {
			return false
		}
	}
	return true
}

func rowLookup(fn *ir.Func) bool {
	return fn != nil && typecheck.Target.OwnershipSummaries[fn].Result == rowResult
}

// Accept only a direct element address. The defining package and
// every importer check the table independently. In particular a local
// slice of the same type cannot stand in for the package variable.
func returnedRow(fn *ir.Func, v ir.Node) *ir.IndexExpr {
	a, ok := v.(*ir.AddrExpr)
	if !ok || a.Op() != ir.OADDR || len(a.Init()) != 0 || !types.Identical(a.Type(), fn.Type().Result(0).Type) {
		return nil
	}
	i, ok := a.X.(*ir.IndexExpr)
	if !ok || i.Op() != ir.OINDEX || len(i.Init()) != 0 || !rowTable(i.X) ||
		!types.Identical(i.Type(), i.X.Type().Elem()) || !types.Identical(i.Type(), a.Type().Elem()) {
		return nil
	}
	return i
}

func (c *checker) returnRow(v ir.Node) {
	if ir.IsNil(v) && len(v.Init()) == 0 {
		return
	}
	i := returnedRow(c.fn, v)
	if i == nil {
		reject(v, "expected a direct address in a read-only record table")
		return
	}
	c.checkRowIndex(i)
}

// Identifying the binding by its defining call also protects uses
// outside ordinary expression checking, such as assignment targets.
func rowBinding(x *ir.Name) *ir.AssignStmt {
	if x.Class != ir.PAUTO || !x.Type().IsPtr() {
		return nil
	}
	as, ok := x.Defn.(*ir.AssignStmt)
	if !ok || as.X != x || !as.Def || !rowLookup(directTarget(as.Y)) {
		return nil
	}
	return as
}

func rowBorrowUse(fn *ir.Func, x *ir.Name, as *ir.AssignStmt, parent, grand ir.Node) bool {
	if x.Curfn != fn || x.IsClosureVar() || x.Addrtaken() {
		return false
	}
	switch n := parent.(type) {
	case *ir.Decl:
		return n.X == x
	case *ir.AssignStmt:
		return n == as
	case *ir.BinaryExpr:
		return nilOperand(n) == x
	}
	return rowField(parent, x) && tableValueRead(parent, grand)
}

func (c *checker) checkLookup(call *ir.CallExpr, use ir.Node, row *ir.Name) {
	if c.effects.lookups == nil {
		c.effects.lookups = make(map[*ir.CallExpr]lookupGuard)
	}
	target := directTarget(call)
	c.effects.lookups[call] = lookupGuard{use, row, target}
	c.call(call, false)
	if rowLookup(target) {
		// Preserve the origin of the borrow for the pre-walk audit.
		call.NoInline = true
	}
}

func (c *checker) bindLookup(x *ir.Name, as *ir.AssignStmt) {
	call := as.Y.(*ir.CallExpr)
	if x.Curfn != c.fn || x.Addrtaken() || x.IsClosureVar() || ir.Reassigned(x) ||
		len(call.Init()) != 0 || call.GoDefer || call.IsDDD || !types.Identical(x.Type(), call.Type()) {
		reject(as, "lookup requires a single immutable binding")
		return
	}
	c.checkLookup(call, as, x)
	c.live[x] = -1
	c.bindings = append(c.bindings, x)
}

func (c *checker) testLookup(test *ir.BinaryExpr) bool {
	switch x := nilOperand(test).(type) {
	case *ir.Name:
		return rowBinding(x) != nil && c.live[x] == -1
	case *ir.CallExpr:
		if rowLookup(directTarget(x)) && !x.GoDefer && !x.IsDDD {
			c.checkLookup(x, test, nil)
			return true
		}
	}
	return false
}

// Record individual reads, including hidden operands. Verify both
// before rewriting and on the body handed to walk. A shared operand
// must be safe at every occurrence, even on different paths.
type rowReads []*ir.SelectorExpr

func (reads rowReads) verify(fn *ir.Func) {
	if len(reads) == 0 {
		return
	}
	g := newForwardGraph()
	sites := make(map[ir.Node][]*flowPoint, len(reads))
	for _, read := range reads {
		sites[read] = nil
	}
	g.forward.sites = sites
	entry := g.list(fn.Body, new(flowPoint), flowTargets{})
	for _, read := range reads {
		points := sites[read]
		if !g.valid || len(points) == 0 || !g.forward.provesPresent(entry, points[0], read.X.(*ir.Name)) {
			reject(read, "lookup may return nil; check the result before reading its fields")
			return
		}
		sites[read] = points[1:]
	}
}

// Walk backwards from the read. Every path to the definition or
// function entry must cross a non-nil edge for this exact binding.
// Reaching the definition again in a loop invalidates the old fact.
func (f *forwardFlow) provesPresent(entry, read *flowPoint, x *ir.Name) bool {
	work := []*flowPoint{read}
	for len(work) != 0 {
		p := work[len(work)-1]
		work = work[:len(work)-1]
		if p.seen == x {
			continue
		}
		p.seen = x
		if p == entry || p.def == x {
			return false
		}
		for _, pred := range p.pred {
			if test := f.comparison[pred]; test != nil && nilOperand(test) == x {
				next := f.next[pred]
				// Only the edge taken when x is non-nil proves presence.
				if len(next) == 2 && next[0] != next[1] &&
					(test.Op() == ir.ONE && next[0] == p || test.Op() == ir.OEQ && next[1] == p) {
					continue
				}
			}
			work = append(work, pred)
		}
	}
	return true
}
