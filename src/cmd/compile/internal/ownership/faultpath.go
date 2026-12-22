// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
)

// An inputOffset is k + x or k - x for an unchanged integer input.
// A nil parameter denotes a constant. Arithmetic wraps at the parameter
// width. The low bits of a uint64 suffice for every integer type.
type inputOffset struct {
	x   *ir.Name
	k   uint64
	neg bool
}

type faultPath struct {
	fn     *ir.Func
	oracle func() *ir.ReassignOracle
	checks map[*ir.Name]map[ir.Node][]inputCheck
	locals map[*ir.Name]*inputOffset
}

// Follow single definitions, including snapshots. Extend the offset
// only across operations that are invertible at the original width.
func (p *faultPath) offset(v ir.Node) (inputOffset, bool) {
	if v == nil || !v.Type().IsInteger() || len(v.Init()) != 0 {
		return inputOffset{}, false
	}
	switch n := v.(type) {
	case *ir.BasicLit:
		if ir.IsConst(n, constant.Int) {
			if n.Type().IsSigned() {
				return inputOffset{k: uint64(ir.Int64Val(n))}, true
			}
			return inputOffset{k: ir.Uint64Val(n)}, true
		}
	case *ir.Name:
		if n.Curfn != p.fn || n.IsClosureVar() || n.Addrtaken() {
			break
		}
		if n.Class == ir.PPARAM {
			// The path walk checks stores before this specific use. A store
			// after evaluation (as in x %= d) is harmless.
			return inputOffset{x: n}, true
		}
		if n.Class != ir.PAUTO || n.Defn == nil || p.oracle().Reassigned(n) {
			break
		}
		// A chain of shared initializers can describe an exponential
		// expression tree. Visit each local definition only once.
		if a, seen := p.locals[n]; seen {
			if a == nil {
				break
			}
			return *a, true
		}
		if p.locals == nil {
			p.locals = make(map[*ir.Name]*inputOffset)
		}
		p.locals[n] = nil
		rhs := assignmentValue(n.Defn, n)
		if rhs != nil && rhs.Type() == n.Type() {
			a, ok := p.offset(rhs)
			if ok {
				p.locals[n] = &a
			}
			return a, ok
		}
	case *ir.UnaryExpr:
		if n.Op() == ir.ONEG || n.Op() == ir.OBITNOT {
			a, ok := p.offset(n.X)
			a.neg = !a.neg
			a.k = -a.k
			if n.Op() == ir.OBITNOT {
				a.k--
			}
			return a, ok
		}
	case *ir.BinaryExpr:
		if n.Op() != ir.OADD && n.Op() != ir.OSUB {
			break
		}
		a, ok := p.offset(n.X)
		if !ok {
			break
		}
		b, ok := p.offset(n.Y)
		if !ok || a.x != nil && b.x != nil {
			break
		}
		if n.Op() == ir.OSUB {
			b.k = -b.k
			b.neg = !b.neg
		}
		if a.x == nil {
			a, b = b, a
		}
		a.k += b.k
		return a, true
	}
	return inputOffset{}, false
}

// An inputWindow represents consecutive bit patterns of one argument.
// Evaluate the first pattern and shorten the window at each comparison
// so every remaining pattern follows the same edges. The next walk
// starts just past last. Cost depends on comparisons, not word size.
type inputWindow struct {
	first, last uint64
	mask        uint64
}

// value returns the ordered value at first and its slope. Flipping
// the sign bit rotates signed order into unsigned order. Stop before
// wraparound so the expression stays linear throughout the window.
func (w *inputWindow) value(a inputOffset, sign uint64) (uint64, int) {
	if a.x == nil {
		return a.k, 0
	}
	if a.neg {
		v := ((a.k - w.first) ^ sign) & w.mask
		w.last = w.first + min(w.last-w.first, v)
		return v, -1
	}
	v := ((a.k + w.first) ^ sign) & w.mask
	w.last = w.first + min(w.last-w.first, w.mask-v)
	return v, 1
}

// Keep the ordering unchanged up to (but excluding) equality or a
// crossing. Only the distance and relative slope matter. In particular
// x and k-x can cross between two values without ever being equal.
func (w *inputWindow) compare(a, b inputOffset, sign uint64, op ir.Op) bool {
	left, dl := w.value(a, sign)
	right, dr := w.value(b, sign)
	var distance, rate uint64
	switch {
	case left == right && dl != dr:
		w.last = w.first
	case left < right && dl > dr:
		distance, rate = right-left, uint64(dl-dr)
	case left > right && dr > dl:
		distance, rate = left-right, uint64(dr-dl)
	}
	if rate != 0 {
		w.last = w.first + min(w.last-w.first, (distance-1)/rate)
	}
	switch op {
	case ir.OEQ:
		return left == right
	case ir.ONE:
		return left != right
	case ir.OLT:
		return left < right
	case ir.OLE:
		return left <= right
	case ir.OGT:
		return left > right
	case ir.OGE:
		return left >= right
	}
	panic("invalid comparison")
}

func (p *faultPath) condition(n ir.Node, x *ir.Name, w *inputWindow) (bool, bool) {
	test, ok := n.(*ir.BinaryExpr)
	if !ok || !test.Op().IsCmp() || len(test.Init()) != 0 {
		return false, false
	}
	var sign uint64
	if x.Type().IsSigned() {
		sign = 1 + (w.mask >> 1)
	}
	operand := func(v ir.Node) (inputOffset, bool) {
		a, ok := p.offset(v)
		if a.x == nil {
			a.k = (a.k ^ sign) & w.mask
		}
		return a, ok && (a.x == nil || a.x == x)
	}
	a, ok := operand(test.X)
	if !ok {
		return false, false
	}
	b, ok := operand(test.Y)
	if !ok || a.x == nil && b.x == nil {
		return false, false
	}
	return w.compare(a, b, sign, test.Op()), true
}

// inputCheck models an unsigned failure comparison. Keep constants
// at full width: an int8 index can address an array of length 256.
type inputCheck struct {
	site ir.Node
	a, b inputOffset
	op   ir.Op
}

func (p *faultPath) collect(stmt, site ir.Node) {
	check := func(a inputOffset, op ir.Op, b inputOffset) {
		x := a.x
		if x == nil {
			x = b.x
		}
		if x == nil || b.x != nil && x != b.x {
			return
		}
		if p.checks == nil {
			p.checks = make(map[*ir.Name]map[ir.Node][]inputCheck)
		}
		m := p.checks[x]
		if m == nil {
			m = make(map[ir.Node][]inputCheck)
			p.checks[x] = m
		}
		m[stmt] = append(m[stmt], inputCheck{site, a, b, op})
	}
	// Every count must be nonnegative. If the upper bound is
	// dynamic, a negative count still gives a definite failure.
	count := func(v ir.Node) (inputOffset, bool) {
		a, ok := p.offset(v)
		if ok && a.x != nil && v.Type().IsSigned() {
			check(a, ir.OGT, inputOffset{k: indexTypeMax(v.Type())})
		}
		return a, ok
	}
	order := func(low, high ir.Node) {
		a, ok := count(low)
		if !ok {
			return
		}
		if b, ok := p.offset(high); ok {
			check(a, ir.OGT, b)
		}
	}
	arithmetic := func(op ir.Op, v ir.Node) {
		if op == ir.ODIV || op == ir.OMOD {
			if a, ok := p.offset(v); ok {
				check(a, ir.OEQ, inputOffset{})
			}
		} else {
			count(v)
		}
	}
	switch n := site.(type) {
	case *ir.BinaryExpr:
		arithmetic(n.Op(), n.Y)
	case *ir.AssignOpStmt:
		arithmetic(n.AsOp, n.Y)
	case *ir.IndexExpr:
		if n.Bounded() {
			return
		}
		a, ok := count(n.Index)
		if !ok {
			return
		}
		if n.X.Type().IsArray() {
			check(a, ir.OGE, inputOffset{k: uint64(n.X.Type().NumElem())})
		} else if ir.IsConst(n.X, constant.String) {
			check(a, ir.OGE, inputOffset{k: uint64(len(ir.StringVal(n.X)))})
		}
	case *ir.SliceExpr:
		if n.Bounded() {
			return
		}
		order(n.Low, n.High)
		order(n.High, n.Max)
		count(n.Max)
		if ir.IsConst(n.X, constant.String) {
			for _, v := range []ir.Node{n.Low, n.High} {
				if a, ok := p.offset(v); ok {
					check(a, ir.OGT, inputOffset{k: uint64(len(ir.StringVal(n.X)))})
				}
			}
		}
	case *ir.MakeExpr:
		length, capacity := variableSlice(n)
		if length != capacity {
			order(length, capacity)
		}
		if a, ok := count(capacity); ok && n.Type().Elem().Size() > 0 {
			check(a, ir.OGT, inputOffset{k: uint64(maxOwnedBytes / n.Type().Elem().Size())})
		}
	}
}

// A witness requests a checked failure return. Unknown predicates,
// cycles and writes stop the walk. Exhausting the search never
// discharges a run-time check or certifies that an input is safe.
func conditionalFault(fn *ir.Func) ir.Node {
	p := faultPath{fn: fn, oracle: indexOracle(fn)}
	ir.Visit(fn, func(stmt ir.Node) {
		if m := sizeFault(stmt); m != nil {
			p.collect(stmt, m)
		}
		for _, site := range faultSites(stmt) {
			p.collect(stmt, site)
		}
	})
	if len(p.checks) == 0 {
		return nil
	}
	g := newForwardGraph()
	entry := g.list(fn.Body, new(flowPoint), flowTargets{})
	if !g.valid {
		return nil
	}
	for _, x := range fn.Dcl {
		if p.checks[x] != nil {
			if site := p.search(g.forward, entry, x); site != nil {
				return site
			}
		}
	}
	return nil
}

// Each walk checks every site using this parameter, in evaluation
// order. Check a statement before invalidating its destination.
func (p *faultPath) search(f *forwardFlow, entry *flowPoint, x *ir.Name) ir.Node {
	seen := make(map[*flowPoint]bool)
	checks := p.checks[x]
	mask := ^uint64(0) >> (64 - x.Type().Size()*8)
	for first := uint64(0); ; {
		w := inputWindow{first, mask, mask}
		clear(seen)
		for point := entry; point != nil && !seen[point]; {
			seen[point] = true
			n := f.stmt[point]
			for _, c := range checks[n] {
				if w.compare(c.a, c.b, 0, c.op) {
					return c.site
				}
			}
			if n != nil && (n.Op() == ir.ODEFER || writesIndex(n, x, nil)) {
				break
			}
			next := f.next[point]
			if len(next) == 1 {
				point = next[0]
				continue
			}
			if len(next) != 2 {
				break
			}
			yes, ok := p.condition(f.predicate[point], x, &w)
			if !ok {
				break
			}
			point = next[0]
			if !yes {
				point = next[1]
			}
		}
		if w.last == mask {
			return nil
		}
		first = w.last + 1
	}
}
