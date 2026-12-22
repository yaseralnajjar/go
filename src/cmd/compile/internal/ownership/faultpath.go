// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
)

// An inputOffset is k + x or k - x for an unmodified integer parameter.
// A nil parameter denotes a constant. Arithmetic wraps at the parameter
// width. The low bits of a uint64 suffice for every integer type.
type inputOffset struct {
	x   *ir.Name
	k   uint64
	neg bool
}

func (a inputOffset) apply(x uint64) uint64 {
	if a.neg {
		return a.k - x
	}
	return a.k + x
}

// input returns the argument that produces y, modulo the same width.
func (a inputOffset) input(y uint64) uint64 {
	if a.neg {
		return a.k - y
	}
	return y - a.k
}

type faultPath struct {
	fn     *ir.Func
	oracle func() *ir.ReassignOracle
	flow   *forwardFlow
	entry  *flowPoint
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
			// reaches checks stores before this specific use. A store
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

// Shift the sign bit to the top and reverse its ordering for signed
// comparisons. This also discards the unused high bits of narrow values.
func orderedWord(v uint64, width uint, signed bool) uint64 {
	v <<= 64 - width
	if signed {
		v ^= 1 << 63
	}
	return v
}

func (p *faultPath) condition(n ir.Node, x *ir.Name, value uint64) (bool, bool) {
	test, ok := n.(*ir.BinaryExpr)
	if !ok || !test.Op().IsCmp() || len(test.Init()) != 0 {
		return false, false
	}
	key := func(v ir.Node) (uint64, bool) {
		a, ok := p.offset(v)
		if !ok || a.x != nil && a.x != x {
			return 0, false
		}
		t := v.Type()
		k := a.k
		if a.x != nil {
			k = a.apply(value)
		}
		return orderedWord(k, uint(t.Size()*8), t.IsSigned()), true
	}
	a, ok := key(test.X)
	if !ok {
		return false, false
	}
	b, ok := key(test.Y)
	if !ok {
		return false, false
	}
	switch test.Op() {
	case ir.OEQ:
		return a == b, true
	case ir.ONE:
		return a != b, true
	case ir.OLT:
		return a < b, true
	case ir.OLE:
		return a <= b, true
	case ir.OGT:
		return a > b, true
	case ir.OGE:
		return a >= b, true
	}
	return false, false
}

// Walk the actual short-circuit edges for one input. An unknown
// branch, a loop backedge or a possible handler ends the search.
// A witness requests a checked failure return. It never discharges
// a run-time check or certifies that a different input is safe.
func (p *faultPath) reaches(stmt, operand ir.Node, bad uint64) bool {
	a, ok := p.offset(operand)
	if !ok || a.x == nil {
		return false
	}
	if p.flow == nil {
		g := newForwardGraph()
		p.flow = g.forward
		entry := g.list(p.fn.Body, new(flowPoint), flowTargets{})
		if g.valid {
			p.entry = entry
		}
	}
	value := a.input(bad)
	seen := make(map[*flowPoint]bool)
	for point := p.entry; point != nil && !seen[point]; {
		seen[point] = true
		n := p.flow.stmt[point]
		if n == stmt {
			return true
		}
		if n != nil && (n.Op() == ir.ODEFER || writesIndex(n, a.x, nil)) {
			return false
		}
		next := p.flow.next[point]
		switch len(next) {
		case 1:
			point = next[0]
		case 2:
			yes, ok := p.condition(p.flow.predicate[point], a.x, value)
			if !ok {
				return false
			}
			point = next[0]
			if !yes {
				point = next[1]
			}
		default:
			return false
		}
	}
	return false
}

// Find an input that can expose a fault behind a branch or through
// a derived local. Use the same sites as guardFault. Zero is invalid
// for division and remainder, and -1 for shifts and signed indices.
func conditionalFault(fn *ir.Func) ir.Node {
	p := faultPath{fn: fn, oracle: indexOracle(fn)}
	var fault ir.Node
	ir.Any(fn, func(stmt ir.Node) bool {
		for _, site := range faultSites(stmt) {
			var v ir.Node
			op := site.Op()
			switch n := site.(type) {
			case *ir.BinaryExpr:
				v = n.Y
			case *ir.AssignOpStmt:
				op, v = n.AsOp, n.Y
			case *ir.IndexExpr:
				if n.Bounded() || !n.Index.Type().IsSigned() {
					continue
				}
				v = n.Index
			default:
				continue
			}
			bad := ^uint64(0)
			if op == ir.ODIV || op == ir.OMOD {
				bad = 0
			}
			if p.reaches(stmt, v, bad) {
				fault = site
				return true
			}
		}
		return false
	})
	return fault
}
