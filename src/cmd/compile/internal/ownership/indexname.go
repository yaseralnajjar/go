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
	if len(dynamic) != 0 {
		boundLocalIndices(fn, dynamic)
	}
	for at, k := range indices {
		if k == nil {
			at.SetBounded(true)
		} else {
			at.Index = k
		}
	}
}

// An indexInterval contains all possible values of a single-definition
// subscript. Keep the inclusive limits in the same width as indexSpan
// until the storage access checks them against its own extent.
type indexInterval struct {
	lo, hi uint64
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
	if n > 0 && uint64(n-1) <= indexTypeMax(x.Type()) {
		facts.set(x, 0, uint64(n-1))
	}
	return x
}

func (facts *indexIntervals) set(x *ir.Name, lo, hi uint64) {
	if *facts == nil {
		*facts = make(indexIntervals)
	}
	(*facts)[x] = indexInterval{lo, hi}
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
		lo, hi := facts.span(value)
		if lo <= hi && hi < math.MaxInt64 && !oracle().Reassigned(x) {
			facts.set(x, lo, hi)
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
	lo, hi := facts.span(n.Index)
	return base.indexedRange(lo, hi, n.Type().Size())
}

// Locate a pointer-backed array before accounting for the subscript.
// The base must have a fixed offset and no other operands. The caller
// is responsible for checking or visiting the index expression.
func arrayLoanBase(n *ir.IndexExpr) loan {
	if n.Op() != ir.OINDEX || n.RType != nil || len(n.Init()) != 0 ||
		!n.X.Type().IsArray() || !scalar(n.Type()) {
		return loan{}
	}
	base := projectionRange(n.X, nil)
	if base.root == nil || !pointer(base.root.Type()) || base.hi-base.lo != n.X.Type().Size() {
		return loan{}
	}
	return base
}

func (facts indexIntervals) element(n *ir.IndexExpr) loan {
	base := arrayLoanBase(n)
	if base.root == nil {
		return loan{}
	}
	return facts.access(base, n)
}
