// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A specialized search and its lifted literal are both private. Count
// every reference, including hidden operands. Only the exact calls in
// the proof may reach either body. Never grant a bound by package name.
func proveCallbackIndices(pkg *ir.Package, bindings map[*ir.Func]*callbackBinding) {
	if len(bindings) == 0 {
		return
	}
	uses := make(map[*ir.Func]int)
	plan := interfacePlan{entries: make(map[*ir.Func]*interfaceEntry)}
	for fn, b := range bindings {
		uses[fn], uses[b.entry] = 0, 0
		plan.entries[fn] = &interfaceEntry{params: make([]*interfaceParam, fn.Type().NumParams())}
	}
	var visit func(ir.Node) bool
	visit = func(n ir.Node) bool {
		if x, ok := n.(*ir.Name); ok {
			if _, ok := uses[x.Func]; ok {
				uses[x.Func]++
			}
			return false
		}
		if e := plan.entries[directTarget(n)]; e != nil {
			c := n.(*ir.CallExpr)
			if synchronousCallback(c, nil) {
				e.calls = append(e.calls, c)
			}
		}
		return ir.DoChildrenWithHidden(n, visit)
	}
	for _, fn := range pkg.Funcs {
		visit(fn)
	}
	for _, fn := range pkg.Funcs {
		b := bindings[fn]
		e := plan.entries[fn]
		if e == nil {
			continue
		}
		if uses[fn] != len(e.calls) {
			delete(plan.entries, fn)
			continue
		}
		if len(e.calls) == 0 || len(b.args) == 0 || !concreteBody(fn) || !concreteBody(b.entry) {
			continue
		}
		if count := searchCalls(fn, b); count == 0 || count != uses[b.entry] {
			continue
		}
		proveSearchAccess(pkg, fn, e.calls, b)
	}
	// The same closed caller set establishes nonempty buffers for
	// private copies of reductions, including generic instantiations.
	plan.bufferParams(pkg)
}

// Match len(s) and the same captured header. Both the header and
// index must retain their incoming values through the entire callback.
func proveSearchAccess(pkg *ir.Package, fn *ir.Func, sites []*ir.CallExpr, b *callbackBinding) {
	// A stored predicate can be reused. Each caller must pass the
	// measured slice in the same environment slot, even on cold paths.
	slot := -1
	for _, site := range sites {
		i := measuredCapture(site, len(b.args))
		if i < 0 || slot >= 0 && i != slot {
			return
		}
		slot = i
	}
	sig := b.entry.Type()
	if slot < 0 || sig.NumParams() != len(b.args)+1 {
		return
	}
	key, _ := sig.Param(len(b.args)).Nname.(*ir.Name)
	data, _ := sig.Param(slot).Nname.(*ir.Name)
	if key == nil || key.Type() != types.Types[types.TINT] || ir.Reassigned(key) ||
		data == nil || data.Type() != sites[0].Args[slot+1].Type() || ir.Reassigned(data) {
		return
	}
	// Every call supplies the length of the same capture as its limit.
	// On loop exit the lower endpoint may equal the limit, even for
	// empty input. Never export a strict bound for an insertion point.
	limit := &ir.OwnershipLength{Param: slot + 1, Nonnegative: true}
	if lengthSignature(fn.Type(), limit) && !ir.Any(fn, func(n ir.Node) bool {
		return n.Op() == ir.ORETURN && n != fn.Body[2] || n.Op() == ir.ODEFER
	}) {
		fact := pkg.OwnershipSummaries[fn]
		fact.Length = limit
		saveSummary(pkg, fn, fact)
	}
	ir.VisitList(b.entry.Body, func(n ir.Node) {
		if at, ok := n.(*ir.IndexExpr); ok && at.Op() == ir.OINDEX && at.X == data && at.Index == key && len(at.Init()) == 0 {
			at.SetBounded(true)
		}
	})
}

func measuredCapture(site *ir.CallExpr, count int) int {
	if len(site.Args) != count+1 || !synchronousCallback(site, nil) {
		return -1
	}
	length, ok := site.Args[0].(*ir.UnaryExpr)
	if !ok || length.Op() != ir.OLEN || len(length.Init()) != 0 {
		return -1
	}
	src, ok := length.X.(*ir.Name)
	if !ok || !view(src.Type()) && !stringList(src.Type()) && !src.Type().IsString() ||
		src.Class != ir.PAUTO && src.Class != ir.PPARAM || src.IsClosureVar() || src.Addrtaken() || ir.Reassigned(src) {
		return -1
	}
	for i, arg := range site.Args[1:] {
		if arg == src {
			return i
		}
	}
	return -1
}

// searchCalls returns the number of calls proved to receive an index
// in [0,n). Check the loop even when the predicate is not monotone.
// Its result affects which half survives, never the index invariant.
func searchCalls(fn *ir.Func, b *callbackBinding) int {
	sig := fn.Type()
	if len(fn.Body) != 3 || sig.NumParams() != len(b.args)+1 || sig.Param(0).Type != types.Types[types.TINT] {
		return 0
	}
	loop, ok := fn.Body[1].(*ir.ForStmt)
	if !ok || len(loop.Body) != 2 {
		return 0
	}
	c := checker{fn: fn}
	lo, mid, n := c.parameterBisection(loop)
	if lo == nil || n != sig.Param(0).Nname {
		return 0
	}
	test := loop.Body[1].(*ir.IfStmt) // checked by bisectionStep
	invoke := func(v ir.Node, index *ir.Name) bool {
		call, ok := v.(*ir.CallExpr)
		if !ok || call.Op() != ir.OCALLFUNC || call.Fun != b.entry.Nname || !synchronousCallback(call, nil) || len(call.Args) != len(b.args)+1 || call.Args[len(b.args)] != index {
			return false
		}
		for i, arg := range b.args {
			if sig.Param(i+1).Nname != arg || call.Args[i] != arg {
				return false
			}
		}
		return true
	}
	ret, ok := fn.Body[2].(*ir.ReturnStmt)
	if !ok || len(ret.Results) == 0 || ret.Results[0] != lo {
		return 0
	}
	switch cond := test.Cond.(type) {
	case *ir.UnaryExpr:
		if cond.Op() == ir.ONOT && invoke(cond.X, mid) && len(ret.Results) == 1 {
			return 1
		}
	case *ir.BinaryExpr:
		if cond.Op() != ir.OGT || !invoke(cond.X, mid) || !integerLiteral(cond.Y, 0) || len(ret.Results) != 2 {
			return 0
		}
		// On exit lo may equal n. The final probe needs a strict guard.
		and, ok := ret.Results[1].(*ir.LogicalExpr)
		if !ok || and.Op() != ir.OANDAND {
			return 0
		}
		guard, ok := and.X.(*ir.BinaryExpr)
		if !ok || guard.Op() != ir.OLT || guard.X != lo || guard.Y != n {
			return 0
		}
		eq, ok := and.Y.(*ir.BinaryExpr)
		if ok && eq.Op() == ir.OEQ && invoke(eq.X, lo) && integerLiteral(eq.Y, 0) {
			return 2
		}
	}
	return 0
}
