// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// An inputOffset is k + x or k - x for an unchanged integer input.
// A nil parameter denotes a constant. Arithmetic wraps at the parameter
// width. The low bits of a uint64 suffice for every integer type.
type inputOffset struct {
	x        *ir.Name
	k        uint64
	neg      bool
	capacity bool // x denotes cap rather than len of a slice parameter
}

type faultPath struct {
	fn     *ir.Func
	oracle func() *ir.ReassignOracle
	checks map[ir.Node][]inputCheck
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
		if n.Op() == ir.OLEN || n.Op() == ir.OCAP {
			return p.extent(n.X, n.Op() == ir.OCAP)
		}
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

// Use the same input for a length read in a branch and the implicit
// limit of a later access. Slicing may use capacity instead.
func (p *faultPath) extent(v ir.Node, capacity bool) (inputOffset, bool) {
	if ir.IsConst(v, constant.String) {
		return inputOffset{k: uint64(len(ir.StringVal(v)))}, true
	}
	if v.Type().IsArray() {
		return inputOffset{k: uint64(v.Type().NumElem())}, true
	}
	if x, ok := v.(*ir.Name); ok && x.Class == ir.PPARAM && x.Curfn == p.fn && !x.IsClosureVar() && !x.Addrtaken() && (view(x.Type()) || x.Type().IsString()) {
		return inputOffset{x: x, capacity: capacity && x.Type().IsSlice()}, true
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

// inputSearch keeps the current concrete arguments in order of
// first use on the path. A dormant argument costs no additional walks.
type inputSearch struct {
	changed map[*ir.Name]bool
	args    map[*ir.Name]*inputDomain
	caps    map[*ir.Name]*inputDomain
	order   []*inputDomain
	depth   int  // maximum number of advances along one axis
	cut     bool // a deeper pass may reach another input
}

type inputDomain struct {
	inputWindow
	limit  uint64
	steps  int
	length *inputDomain // lower bound on capacity
}

// Length precedes capacity in the search order. A capacity always
// starts at the current length, even after an outer argument advances.
func (s *inputSearch) domain(a inputOffset) *inputDomain {
	d := s.argument(a.x)
	if !a.capacity {
		return d
	}
	if c := s.caps[a.x]; c != nil {
		return c
	}
	if s.caps == nil {
		s.caps = make(map[*ir.Name]*inputDomain)
	}
	c := &inputDomain{inputWindow: inputWindow{d.first, d.limit, d.mask}, limit: d.limit, length: d}
	s.caps[a.x] = c
	s.order = append(s.order, c)
	return c
}

func (s *inputSearch) argument(x *ir.Name) *inputDomain {
	if d := s.args[x]; d != nil {
		return d
	}
	t := x.Type()
	var limit uint64
	switch {
	case t.IsBoolean():
		limit = 1
	case t.IsInteger():
		limit = ^uint64(0)
	default:
		limit = maxOwnedBytes
		if t.IsSlice() && t.Elem().Size() > 0 {
			limit /= uint64(t.Elem().Size())
		}
		t = types.Types[types.TINT]
	}
	mask := ^uint64(0) >> (64 - t.Size()*8)
	limit = min(limit, mask)
	d := &inputDomain{inputWindow: inputWindow{0, limit, mask}, limit: limit}
	s.args[x] = d
	s.order = append(s.order, d)
	return d
}

// Explore shallow combinations first. In a comparison such as
// high <= len(data), each new length can expose another value of high.
// Exhausting that diagonal first could starve an unrelated argument.
// Iterative deepening keeps only the current vector in memory.
func (s *inputSearch) next() bool {
	if s.depth == 0 {
		s.depth = 1
	}
	for i := len(s.order) - 1; i >= 0; i-- {
		d := s.order[i]
		if d.last == d.limit {
			continue
		}
		if len(s.order) > 1 && d.steps >= s.depth {
			s.cut = true
			continue
		}
		d.first, d.last = d.last+1, d.limit
		d.steps++
		s.reset(i + 1)
		return true
	}
	if !s.cut {
		return false
	}
	s.depth *= 2
	s.cut = false
	s.reset(0)
	return true
}

// Restore lengths before capacities. An outer length may have advanced
// even when other arguments separate it from its capacity.
func (s *inputSearch) reset(start int) {
	for _, d := range s.order[start:] {
		d.first, d.last, d.steps = 0, d.limit, 0
		if d.length != nil {
			d.first = d.length.first
		}
	}
}

func (s *inputSearch) compare(a, b inputOffset, sign uint64, op ir.Op) bool {
	if a.x == nil {
		return s.domain(b).compare(a, b, sign, op)
	}
	x := s.domain(a)
	if b.x == nil || b.x == a.x && b.capacity == a.capacity {
		return x.compare(a, b, sign, op)
	}
	// With two inputs the result applies only to this concrete pair.
	// Find the next change along each axis with the other held fixed.
	y := s.domain(b)
	left, _ := x.value(a, sign)
	right, _ := y.value(b, sign)
	y.compare(inputOffset{k: left}, b, sign, op)
	return x.compare(a, inputOffset{k: right}, sign, op)
}

func (p *faultPath) condition(n ir.Node, s *inputSearch) (bool, bool) {
	if result, known := headerOrder(n); known {
		return result, true
	}
	if x, ok := n.(*ir.Name); ok && x.Class == ir.PPARAM && x.Curfn == p.fn &&
		x.Type().IsBoolean() && !x.IsClosureVar() && !x.Addrtaken() && !s.changed[x] {
		return s.compare(inputOffset{x: x}, inputOffset{}, 0, ir.ONE), true
	}
	test, ok := n.(*ir.BinaryExpr)
	if !ok || !test.Op().IsCmp() || len(test.Init()) != 0 {
		return false, false
	}
	a, ok := p.offset(test.X)
	if !ok {
		return false, false
	}
	b, ok := p.offset(test.Y)
	if !ok || a.x == nil && b.x == nil || s.changed[a.x] || s.changed[b.x] {
		return false, false
	}
	t := test.X.Type()
	mask := ^uint64(0) >> (64 - t.Size()*8)
	var sign uint64
	if t.IsSigned() {
		sign = 1 + (mask >> 1)
	}
	if a.x == nil {
		a.k = (a.k ^ sign) & mask
	}
	if b.x == nil {
		b.k = (b.k ^ sign) & mask
	}
	return s.compare(a, b, sign, test.Op()), true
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
		if a.x == nil && b.x == nil {
			return
		}
		if p.checks == nil {
			p.checks = make(map[ir.Node][]inputCheck)
		}
		p.checks[stmt] = append(p.checks[stmt], inputCheck{site, a, b, op})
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
		if limit, ok := p.extent(n.X, false); ok {
			check(a, ir.OGE, limit)
		}
	case *ir.SliceExpr:
		if n.Bounded() {
			return
		}
		order(n.Low, n.High)
		order(n.High, n.Max)
		count(n.Max)
		if limit, ok := p.extent(n.X, n.High != nil); ok {
			for _, v := range []ir.Node{n.Low, n.High, n.Max} {
				if a, ok := p.offset(v); ok {
					check(a, ir.OGT, limit)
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
func conditionalFault(fn *ir.Func, writer writerPrefix) ir.Node {
	p := faultPath{fn: fn, oracle: indexOracle(fn)}
	ir.Visit(fn, func(stmt ir.Node) {
		if m := sizeFault(stmt); m != nil {
			p.collect(stmt, m)
		}
		for _, site := range faultSites(stmt) {
			// If a writer must already supply a checked prefix to a
			// callee, account for its own constant stores in that same
			// contract. Keep looking for unrelated failure paths. A
			// standalone conditional store may intentionally unwind.
			if idx, ok := site.(*ir.IndexExpr); ok && writer.delegates && idx.X == fn.Type().Param(0).Nname {
				if i := bound(idx.Index, -1); i >= 0 && uint64(i) < writer.width {
					continue
				}
			}
			p.collect(stmt, site)
		}
	})
	if len(p.checks) == 0 {
		return nil
	}
	g := newForwardGraph()
	for _, x := range fn.Dcl {
		if x.Class == ir.PPARAM && x.Type().IsBoolean() {
			g.uses[x] = nil
		}
	}
	entry := g.list(fn.Body, new(flowPoint), flowTargets{})
	if !g.valid {
		return nil
	}
	return p.search(g.forward, entry)
}

// Follow only concrete paths. A comparison of independent arguments
// can produce a new boundary for every word value. Bound the number of
// walks by the size of the graph rather than the size of the domains.
func (p *faultPath) search(f *forwardFlow, entry *flowPoint) ir.Node {
	s := inputSearch{args: make(map[*ir.Name]*inputDomain), changed: make(map[*ir.Name]bool)}
	seen := make(map[*flowPoint]bool)
	for range 8 * (1 + len(f.next)) {
		clear(seen)
		clear(s.changed)
		for point := entry; point != nil && !seen[point]; {
			seen[point] = true
			n := f.stmt[point]
			for _, c := range p.checks[n] {
				if !s.changed[c.a.x] && !s.changed[c.b.x] && s.compare(c.a, c.b, 0, c.op) {
					return c.site
				}
			}
			if n != nil {
				if n.Op() == ir.ODEFER {
					break
				}
				// Stores take effect after right hand side evaluation.
				// Invalidate only the inputs written by this statement.
				writesTarget(n, func(v ir.Node) bool {
					if x, ok := v.(*ir.Name); ok && x.Class == ir.PPARAM {
						s.changed[x] = true
					}
					return false
				})
			}
			next := f.next[point]
			if len(next) == 1 {
				point = next[0]
				continue
			}
			if len(next) != 2 {
				break
			}
			yes, ok := p.condition(f.predicate[point], &s)
			if !ok {
				break
			}
			point = next[0]
			if !yes {
				point = next[1]
			}
		}
		if !s.next() {
			break
		}
	}
	return nil
}
