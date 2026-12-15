// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"maps"

	"cmd/compile/internal/ir"
)

type capturePlaces map[loan]bool

// A call may mutate a captured variable. Go orders calls, but does not
// order an ordinary variable read relative to a sibling call. Refuse a
// read/write conflict in one expression to keep results independent of inlining.
func closureOrder(fn *ir.Func, plans map[*ir.Name]*ir.OwnershipClosure) bool {
	writers := make(captureWriters)
	for name, p := range plans {
		if len(p.Literal.Func.ClosureVars) == 0 {
			continue
		}
		writes := make(capturePlaces)
		record := func(dst ir.Node) {
			if dst == nil {
				return
			}
			if v, ok := ir.OuterValue(dst).(*ir.Name); ok && v.Curfn == p.Literal.Func && v.IsClosureVar() {
				l := projectionRange(dst, v)
				if l.root == nil {
					// A variable subscript may touch any element.
					l = whole(v)
				}
				writes[l] = true
			}
		}
		ir.VisitList(p.Literal.Func.Body, func(n ir.Node) {
			switch n := n.(type) {
			case *ir.AssignStmt:
				record(n.X)
			case *ir.AssignOpStmt:
				record(n.X)
			case *ir.AssignListStmt:
				for _, v := range n.Lhs {
					record(v)
				}
			case *ir.RangeStmt:
				record(n.Key)
				record(n.Value)
			}
		})
		if len(writes) != 0 {
			writers[name] = writes
		}
	}
	return writers.check(fn)
}

type captureWriters map[*ir.Name]capturePlaces

// A copied slice or pointer can still refer to mutable storage. Treat
// every stable borrow as writable until checking the lifted call. Check
// ordering on the original operands, before replacing the environment.
func (writers captureWriters) borrow(callee *ir.Name, arg ir.Node) {
	if !pointer(arg.Type()) && !view(arg.Type()) {
		return
	}
	if a, ok := arg.(*ir.AddrExpr); ok {
		arg = a.X
	}
	if writers[callee] == nil {
		writers[callee] = make(capturePlaces)
	}
	writers[callee][whole(arg.(*ir.Name))] = true
}

func (writers captureWriters) check(fn *ir.Func) bool {
	if n := unorderedCapture(fn, writers); n != nil {
		reject(n, "read of a closure capture is unordered with a call that writes it")
		return false
	}
	return true
}

func unorderedCapture(fn *ir.Func, writers map[*ir.Name]capturePlaces) ir.Node {
	if len(writers) == 0 {
		return nil
	}

	mutable := make(map[*ir.Name]bool)
	for _, writes := range writers {
		for l := range writes {
			mutable[l.root] = true
		}
	}

	// Argument reads finish before the call returns. Go orders that call
	// before subsequent sibling calls. A plain operand has no such bound.
	type access struct{ loose, arguments, writes capturePlaces }
	combine := func(dst *capturePlaces, src capturePlaces) {
		if len(src) == 0 {
			return
		}
		if *dst == nil {
			*dst = src
		} else {
			maps.Copy(*dst, src)
		}
	}
	conflict := func(reads, writes capturePlaces) bool {
		for r := range reads {
			for w := range writes {
				if r.root == w.root && r.overlaps(w) {
					return true
				}
			}
		}
		return false
	}
	var unordered ir.Node
	var visit func(ir.Node) access
	visit = func(n ir.Node) access {
		var a access
		if name, ok := n.(*ir.Name); ok {
			if mutable[name] {
				a.loose = capturePlaces{whole(name): true}
			}
			return a
		}
		// Computing &x reads no value from x. Lifted callbacks pass an
		// address for mutable locals, and sibling calls are ordered.
		// Still visit compound addresses for reads in their operands.
		if addr, ok := n.(*ir.AddrExpr); ok && addr.Op() == ir.OADDR && len(addr.Init()) == 0 {
			if _, ok := addr.X.(*ir.Name); ok {
				return a
			}
		}
		// A constant projection has no other operands to evaluate.
		// For an unknown index visit both the array and the index.
		if n.Op() == ir.ODOT || n.Op() == ir.OINDEX {
			if x, ok := ir.OuterValue(n).(*ir.Name); ok && mutable[x] {
				if l := projectionRange(n, x); l.root != nil {
					a.loose = capturePlaces{l: true}
					return a
				}
			}
		}
		// Distinct statements execute sequentially. An assignment to a
		// bare name stores the result after its RHS has finished.
		merge := n.Type() != nil
		switch n := n.(type) {
		case *ir.AssignOpStmt:
			merge = true
		case *ir.AssignStmt:
			_, bare := n.X.(*ir.Name)
			merge = !bare
		case *ir.AssignListStmt:
			merge = true
		}
		ir.DoChildren(n, func(child ir.Node) bool {
			b := visit(child)
			if merge {
				if unordered == nil && n.Op() != ir.OANDAND && n.Op() != ir.OOROR && (conflict(a.loose, b.writes) || conflict(b.loose, a.writes) || conflict(b.arguments, a.writes)) {
					unordered = n
				}
				combine(&a.loose, b.loose)
				combine(&a.arguments, b.arguments)
				combine(&a.writes, b.writes)
			}
			return false
		})
		if c, ok := n.(*ir.CallExpr); ok {
			combine(&a.arguments, a.loose)
			a.loose = nil
			name, _ := c.Fun.(*ir.Name)
			if w := writers[name]; w != nil {
				if a.writes == nil {
					a.writes = maps.Clone(w)
				} else {
					maps.Copy(a.writes, w)
				}
			}
		}
		return a
	}
	for _, n := range fn.Body {
		visit(n)
	}
	return unordered
}
