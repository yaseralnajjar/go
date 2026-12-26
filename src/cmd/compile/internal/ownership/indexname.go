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
func resolveIndexNames(fn *ir.Func, lengths lengthWindows) callOrders {
	var facts indexIntervals
	oracle := indexOracle(fn)
	indices := make(map[*ir.IndexExpr]ir.Node)
	var calls map[ir.Node]*flowPoint
	reads := make(map[*ir.IndexExpr]*flowPoint)
	windows := make(map[*ir.SliceExpr]*flowPoint)
	var dynamic map[*ir.IndexExpr]*flowPoint
	var endpoints map[*ir.SliceExpr]*flowPoint
	// The proof for a reflected subscript must use the original
	// operand at the access, even when its definition is immutable.
	checkDynamic := func(at *ir.IndexExpr) {
		t := at.X.Type()
		if !t.IsArray() || t.NumElem() == 0 || t.HasPointers() || !stableOffset(at.Index) {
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
		if call, ok := n.(*ir.CallExpr); ok && len(call.Args) >= 2 {
			views := 0
			for _, arg := range call.Args {
				if arg.Type() != nil && arg.Type().IsSlice() {
					views++
				}
			}
			if views >= 2 {
				if calls == nil {
					calls = make(map[ir.Node]*flowPoint)
				}
				calls[n] = nil
			}
		}
		if s, ok := n.(*ir.SliceExpr); ok && len(s.Init()) == 0 {
			if _, ok := s.X.(*ir.Name); ok && (s.Op() == ir.OSLICE || s.Op() == ir.OSLICE3 || s.Op() == ir.OSLICESTR) {
				windows[s] = nil
			}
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
		if x, ok := at.X.(*ir.Name); ok && (x.Type().IsSlice() || x.Type().IsString()) {
			reads[at] = nil
		}
		x, ok := at.Index.(*ir.Name)
		if !ok {
			if t := at.X.Type(); t.IsArray() && facts.fits(at.Index, t.NumElem()) {
				indices[at] = nil
			} else {
				checkDynamic(at)
			}
			return
		}
		if x.Class == ir.PPARAM && x.Type().IsInteger() {
			checkDynamic(at)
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
			checkDynamic(at)
		}
	})
	var orders callOrders
	if len(reads)+len(windows) > 0 {
		orders = proveOrder(fn, reads, windows, calls, lengths)
	}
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
	return orders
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

// integerTrips is an upper bound on the number of iterations of
// an integer range. Keep an unknown count distinct from an empty
// range. A negative signed operand cannot increase the trip count.
func (facts indexIntervals) integerTrips(n ir.Node) int64 {
	if _, hi := facts.span(n); hi <= math.MaxInt64 {
		return int64(hi)
	}
	return -1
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
		n = max(0, facts.integerTrips(r.X))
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
	facts.recordValue(fn, n, oracle, nil)
}

func (facts *indexIntervals) recordValue(fn *ir.Func, n ir.Node, oracle func() *ir.ReassignOracle, calls *indexCalls) {
	record := func(dst, value ir.Node) {
		x, ok := dst.(*ir.Name)
		if !ok || x.Defn != n || x.Class != ir.PAUTO || x.Curfn != fn ||
			x.AutoTemp() || x.IsClosureVar() || x.Addrtaken() || !x.Type().IsInteger() ||
			value == nil || len(value.Init()) != 0 || !types.Identical(value.Type(), x.Type()) {
			return
		}
		r := facts.evaluate(value, calls)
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

// Keep names and evaluation sites distinct. A mutable name may select
// disjoint regions at two different reads. Both liveness and forward
// checking use the facts for the original expression at each read.
type arrayFacts struct {
	indexIntervals
	sites map[ir.Node]indexInterval
}

func (facts arrayFacts) selection(n *ir.IndexExpr) indexInterval {
	r := facts.interval(n.Index)
	if b, ok := facts.sites[n]; ok {
		size := uint64(n.X.Type().NumElem())
		if b.hi < size && r.hi >= size {
			return b
		}
	}
	return r
}

func (facts arrayFacts) access(base loan, n *ir.IndexExpr) loan {
	return facts.selection(n).access(base, n)
}

func (r indexInterval) access(base loan, n *ir.IndexExpr) loan {
	width := n.Type().Size()
	if base.ranged {
		return r.projectArray(base, n.X.Type().Size(), width)
	}
	l := base.indexedRange(r.lo, r.hi, width)
	// Retain element boundaries for later projections, even if
	// adjacent rows have no gap between them.
	if l.ranged && l.hi >= 0 && width > 0 && width <= math.MaxUint32 &&
		r.step <= math.MaxUint32/uint64(width) && (r.step > 1 || n.Type().IsStruct() || n.Type().IsArray()) {
		l.Width = uint32(width)
		l.Stride = uint32(r.step * uint64(width))
	}
	return l
}

// Project the selected columns inside each row. Keep the parent
// unchanged when the row does not have a known layout.
func (r indexInterval) projectArray(base loan, row, width int64) loan {
	if row <= 0 || width <= 0 || r.lo > r.hi || r.hi >= uint64(row/width) ||
		r.step > r.hi-r.lo || r.step == 0 && r.hi != r.lo {
		return base
	}
	start, end := int64(r.lo)*width, (int64(r.hi)+1)*width
	return base.project(row, start, end, width, int64(r.step)*width)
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

func (facts arrayFacts) element(v ir.Node) (loan, *ir.IndexExpr) {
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
