// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"math"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Resolve immutable local offsets before deriving loans. The forward
// and backward passes then see the same constant projection. Keep
// bounds checks independent: knowing the index says nothing about the
// length of a slice. Collect all proofs before changing the IR on which
// the reassignment oracle depends.
func resolveIndexNames(fn *ir.Func) {
	var writes *ir.ReassignOracle
	var indices map[*ir.IndexExpr]ir.Node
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
		at, ok := n.(*ir.IndexExpr)
		if !ok || at.Op() != ir.OINDEX || at.RType != nil || len(at.Init()) != 0 {
			return
		}
		x, ok := at.Index.(*ir.Name)
		if !ok {
			if at.Index.Op() == ir.OSUB {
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
		if writes == nil {
			writes = new(ir.ReassignOracle)
			writes.Init(fn)
			indices = make(map[*ir.IndexExpr]ir.Node)
		}
		// Follow ordinary copies and individual components of parallel
		// declarations. Never convert across index types. Treat the
		// proven value as an offset, without folding the base expression.
		v := writes.StaticValue(x)
		if v == nil || len(v.Init()) != 0 || !types.Identical(v.Type(), x.Type()) {
			return
		}
		if bound(v, -1) >= 0 {
			indices[at] = ir.NewBasicLit(at.Pos(), x.Type(), v.Val())
		} else if t := at.X.Type(); t.IsArray() && indexFits(v, t.NumElem()) {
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

// Snapshot the range before the checker rewrites the function. A copy
// can use the fact after leaving the block where it took the address.
func (c *checker) recordArrayIndex(x *ir.Name, writes *ir.ReassignOracle) {
	if _, seen := c.arrayIndices[x]; seen || x.Addrtaken() || writes.Reassigned(x) {
		return
	}
	v := writes.StaticValue(x)
	if v == nil || len(v.Init()) != 0 || !types.Identical(v.Type(), x.Type()) {
		return
	}
	lo, hi := indexSpan(v)
	if lo > hi || hi >= math.MaxInt64 {
		return
	}
	if c.arrayIndices == nil {
		c.arrayIndices = make(indexIntervals)
	}
	c.arrayIndices[x] = indexInterval{lo, hi}
}

func (facts indexIntervals) access(base loan, n *ir.IndexExpr) loan {
	width := n.Type().Size()
	if x, ok := n.Index.(*ir.Name); ok {
		if span, ok := facts[x]; ok {
			return base.indexedRange(span.lo, span.hi, width)
		}
	}
	return base.indexed(n.Index, width)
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
