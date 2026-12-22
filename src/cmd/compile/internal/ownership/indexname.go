// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"math"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Build the reassignment oracle only if this pass needs it. Each
// pass has its own snapshot because earlier passes can rewrite the IR.
func indexOracle(fn *ir.Func) func() *ir.ReassignOracle {
	var writes *ir.ReassignOracle
	return func() *ir.ReassignOracle {
		if writes == nil {
			writes = new(ir.ReassignOracle)
			writes.Init(fn)
		}
		return writes
	}
}

// Resolve immutable local offsets before deriving loans. The forward
// and backward passes then see the same constant projection. Keep
// bounds checks independent: knowing the index says nothing about the
// length of a slice. Collect all proofs before changing the IR on which
// the reassignment oracle depends.
func resolveIndexNames(fn *ir.Func) {
	var facts indexIntervals
	oracle := indexOracle(fn)
	indices := make(map[*ir.IndexExpr]ir.Node)
	var dynamic map[*ir.IndexExpr]*flowPoint
	var endpoints map[*ir.SliceExpr]*flowPoint
	// The proof for a reflected subscript must use the original
	// operand at the access, even when its definition is immutable.
	checkDynamic := func(at *ir.IndexExpr, v ir.Node) {
		t := at.X.Type()
		if !t.IsArray() || t.NumElem() == 0 || t.HasPointers() || indexOperand(v, t.NumElem()) == nil {
			return
		}
		if dynamic == nil {
			dynamic = make(map[*ir.IndexExpr]*flowPoint)
		}
		dynamic[at] = nil
	}
	ir.VisitList(fn.Body, func(n ir.Node) {
		if r, ok := n.(*ir.RangeStmt); ok && r.Def && r.Key != nil {
			facts.recordRange(fn, r, oracle())
			return
		}
		facts.recordDefinition(fn, n, oracle)
		if s, ok := n.(*ir.SliceExpr); ok && len(s.Init()) == 0 {
			if endpointLiteral(s.Low) != nil || endpointLiteral(s.High) != nil || endpointLiteral(s.Max) != nil {
				if endpoints == nil {
					endpoints = make(map[*ir.SliceExpr]*flowPoint)
				}
				endpoints[s] = nil
			}
			return
		}
		at, ok := n.(*ir.IndexExpr)
		if !ok || at.Op() != ir.OINDEX || at.RType != nil || len(at.Init()) != 0 {
			return
		}
		x, ok := at.Index.(*ir.Name)
		if !ok {
			if t := at.X.Type(); t.IsArray() && facts.fits(at.Index, t.NumElem()) {
				indices[at] = nil
			} else if at.Index.Op() == ir.OSUB {
				checkDynamic(at, at.Index)
			}
			return
		}
		if x.Class == ir.PPARAM && x.Type().IsInteger() {
			checkDynamic(at, x)
			return
		}
		if x.Class != ir.PAUTO || x.Curfn != fn || x.IsClosureVar() || x.AutoTemp() || x.Addrtaken() || !x.Type().IsInteger() {
			return
		}
		if !at.X.Type().IsArray() && !at.X.Type().IsSlice() {
			return
		}
		// Follow ordinary copies and individual components of parallel
		// declarations. Never convert across index types. Treat the
		// proven value as an offset, without folding the base expression.
		v := oracle().StaticValue(x)
		if v == nil || len(v.Init()) != 0 || !types.Identical(v.Type(), x.Type()) {
			return
		}
		if bound(v, -1) >= 0 {
			indices[at] = ir.NewBasicLit(at.Pos(), x.Type(), v.Val())
		} else if t := at.X.Type(); t.IsArray() && facts.fits(v, t.NumElem()) {
			// Keep the original value and its evaluation. The length
			// of an array cannot change between definition and use.
			indices[at] = nil
		} else {
			checkDynamic(at, v)
		}
	})
	if len(dynamic) != 0 || len(endpoints) != 0 {
		boundLocalIndices(fn, dynamic, endpoints)
	}
	for at, k := range indices {
		if k == nil {
			at.SetBounded(true)
		} else {
			at.Index = k
		}
	}
}

type indexIntervals map[*ir.Name]indexInterval

// Use the entire set of keys, including later iterations reachable
// from the borrow. Only integer counts and arrays give a numeric bound here.
// In particular, a channel with a known capacity can yield arbitrary keys.
func (facts *indexIntervals) recordRange(fn *ir.Func, r *ir.RangeStmt, writes *ir.ReassignOracle) *ir.Name {
	x, ok := r.Key.(*ir.Name)
	if !ok || !r.Def || x.Defn != r || x.Curfn != fn || x.Class != ir.PAUTO ||
		x.IsClosureVar() || ir.IsBlank(x) || x.Addrtaken() || !x.Type().IsInteger() || writes.Reassigned(x) {
		return nil
	}
	n := facts.rangeLimit(r)
	if n > 0 && uint64(n-1) <= indexTypeMax(x.Type()) {
		facts.set(x, interval(0, uint64(n-1)))
	}
	return x
}

// rangeLimit bounds the key produced by a successful iteration.
// A zero limit carries no information about the key.
func (facts indexIntervals) rangeLimit(r *ir.RangeStmt) int64 {
	var n int64
	switch t := r.X.Type(); {
	case t.IsArray():
		n = t.NumElem()
	case t.IsPtr() && t.Elem().IsArray():
		n = t.Elem().NumElem()
	case t.IsInteger():
		// Range evaluates the count once. Even when the count varies
		// between invocations, the key is strictly below its upper bound.
		if _, hi := facts.span(r.X); hi <= math.MaxInt64 {
			n = int64(hi)
		}
	}
	return n
}

func (facts *indexIntervals) set(x *ir.Name, r indexInterval) {
	if *facts == nil {
		*facts = make(indexIntervals)
	}
	(*facts)[x] = r
}

// Record intervals at definitions, never at uses. A saved offset can
// depend on a previous local even if that local never appears in an
// index itself. In a parallel declaration the new names are not in
// scope on the right. Ignore existing names and all later writes.
func (facts *indexIntervals) recordDefinition(fn *ir.Func, n ir.Node, oracle func() *ir.ReassignOracle) {
	record := func(dst, value ir.Node) {
		x, ok := dst.(*ir.Name)
		if !ok || x.Defn != n || x.Class != ir.PAUTO || x.Curfn != fn ||
			x.AutoTemp() || x.IsClosureVar() || x.Addrtaken() || !x.Type().IsInteger() ||
			value == nil || len(value.Init()) != 0 || !types.Identical(value.Type(), x.Type()) {
			return
		}
		r := facts.interval(value)
		if r.hi < math.MaxInt64 && !oracle().Reassigned(x) {
			facts.set(x, r)
		}
	}
	switch a := n.(type) {
	case *ir.AssignStmt:
		record(a.X, a.Y)
	case *ir.AssignListStmt:
		if a.Op() == ir.OAS2 && len(a.Lhs) == len(a.Rhs) {
			for i, x := range a.Lhs {
				record(x, a.Rhs[i])
			}
		}
	}
}

func (facts indexIntervals) access(base loan, n *ir.IndexExpr) loan {
	return facts.interval(n.Index).access(base, n)
}

func (r indexInterval) access(base loan, n *ir.IndexExpr) loan {
	width := n.Type().Size()
	if base.ranged {
		return r.projectArray(base, n.X.Type().Size(), width)
	}
	l := base.indexedRange(r.lo, r.hi, width)
	// Retain element boundaries for later projections, even if
	// adjacent rows have no gap between them.
	if l.ranged && l.hi >= 0 && width > 0 && width <= math.MaxUint16 &&
		r.step <= math.MaxUint32/uint64(width) && (r.step > 1 || n.Type().IsStruct() || n.Type().IsArray()) {
		l.width = uint16(width)
		l.stride = uint32(r.step * uint64(width))
	}
	return l
}

// The address of a selected element is the first address plus a
// multiple of the row stride and a multiple of the column stride.
// For adjacent rows their gcd describes a superset of those starts.
// For separated rows keep each column interval inside its row. Filling
// a gap can mix fields protected by different locks. A constant column
// always retains the row stride.
// If an earlier projection lost the layout, keep the enclosing loan.
func (r indexInterval) projectArray(base loan, row, width int64) loan {
	if base.stride == 0 || row != int64(base.width) || width <= 0 || r.lo > r.hi ||
		r.hi >= uint64(row/width) || r.step > r.hi-r.lo || r.step == 0 && r.hi != r.lo {
		return base
	}
	start, end := int64(r.lo)*width, (int64(r.hi)+1)*width
	if int64(base.stride) == row {
		stride := gcd(uint64(base.stride), r.step*uint64(width))
		if stride < uint64(width) {
			return base
		}
		base.width, base.stride = uint16(width), uint32(stride)
	} else {
		base.width = uint16(end - start)
	}
	base.lo += start
	base.hi -= row - end
	return base
}

// Peel fixed field selections without looking through a dereference
// or skipping a hidden operand.
func arraySubscript(v ir.Node) *ir.IndexExpr {
	for {
		switch n := v.(type) {
		case *ir.IndexExpr:
			return n
		case *ir.SelectorExpr:
			if n.Op() != ir.ODOT || n.Prealloc != nil || len(n.Init()) != 0 {
				return nil
			}
			v = n.X
		default:
			return nil
		}
	}
}

// Locate a scalar within a pointer-backed array. The base must have
// a fixed offset and no other operands. The caller must still visit the
// subscript, which may access a different loan or require a check.
func scalarArrayAccess(v ir.Node) (loan, *ir.IndexExpr) {
	if !scalar(v.Type()) {
		return loan{}, nil
	}
	n := arraySubscript(v)
	if n == nil || n.Op() != ir.OINDEX || n.RType != nil || len(n.Init()) != 0 ||
		!n.X.Type().IsArray() || !plain(n.Type()) {
		return loan{}, nil
	}
	base := projectionRange(n.X, nil)
	if base.root == nil || !pointer(base.root.Type()) || base.hi-base.lo != n.X.Type().Size() {
		return loan{}, nil
	}
	return base, n
}

func (facts indexIntervals) element(v ir.Node) (loan, *ir.IndexExpr) {
	base, idx := scalarArrayAccess(v)
	if idx == nil {
		return loan{}, nil
	}
	return facts.access(base, idx).fields(v, idx), idx
}

// Apply the field selections peeled by arraySubscript, innermost first.
func (l loan) fields(v ir.Node, idx *ir.IndexExpr) loan {
	if v == idx {
		return l
	}
	field := v.(*ir.SelectorExpr)
	return l.fields(field.X, idx).field(field)
}
