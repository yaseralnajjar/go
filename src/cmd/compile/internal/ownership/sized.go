// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"math"
	"slices"
)

// sizedSource recognizes make([]T, len(src)) and make([]T, 0, len(src)).
// Restrict the new width so the size in bytes cannot exceed the size of
// existing storage. A string supplies one byte per element.
func sizedSource(m *ir.MakeExpr) *ir.Name {
	if m == nil || m.Op() != ir.OMAKESLICE || len(m.Init()) != 0 || !view(m.Type()) || !appendElement(m.Type().Elem()) {
		return nil
	}
	count := m.Len
	if m.Cap != nil {
		if !integerLiteral(m.Len, 0) {
			return nil
		}
		count = m.Cap
	}
	length, ok := count.(*ir.UnaryExpr)
	if !ok || length.Op() != ir.OLEN || len(length.Init()) != 0 {
		return nil
	}
	src, ok := length.X.(*ir.Name)
	if !ok || src.IsClosureVar() {
		return nil
	}
	width := int64(1)
	if view(src.Type()) {
		width = src.Type().Elem().Size()
	} else if !src.Type().IsString() {
		return nil
	}
	if m.Type().Elem().Size() > width {
		return nil
	}
	return src
}

// largeSlice identifies constant makes beyond the implicit stack
// limit. Keep ordinary stack placement for smaller arrays. A large
// owner can lose its initial backing store on its very first append.
func largeSlice(m *ir.MakeExpr) (extent, bool) {
	length, capacity, ok := fixedDimensions(m)
	if !ok || capacity*m.Type().Elem().Size() <= ir.MaxImplicitStackVarSize {
		return extent{}, false
	}
	return extent{length, capacity}, true
}

// variableSlice identifies a candidate for a runtime-sized allocation.
// Require effect-free machine integers. A single count may be read twice
// by the lowering, and the post-escape check must recover both identities.
func variableSlice(m *ir.MakeExpr) (length, capacity ir.Node) {
	if m == nil || m.Op() != ir.OMAKESLICE || len(m.Init()) != 0 || !view(m.Type()) || !appendElement(m.Type().Elem()) {
		return nil, nil
	}
	length, capacity = m.Len, m.Cap
	if capacity == nil {
		capacity = length
	}
	var named bool
	for _, n := range []ir.Node{length, capacity} {
		if n == nil || len(n.Init()) != 0 || n.Type() != types.Types[types.TINT] {
			return nil, nil
		}
		if x, ok := n.(*ir.Name); ok {
			if x.IsClosureVar() || x.Addrtaken() || x.Class != ir.PAUTO && x.Class != ir.PPARAM {
				return nil, nil
			}
			named = true
		} else if bound(n, -1) < 0 {
			return nil, nil
		}
	}
	if !named {
		return nil, nil
	}
	return length, capacity
}

// A clamped allocation hint such as 2*min(len(src), limit) has
// fixed bounds even if src changes later. Check every operand of min
// for a negative lower bound and rule out overflow before adding or multiplying.
func countLimit(n ir.Node) int64 {
	if n == nil || len(n.Init()) != 0 || n.Type() != types.Types[types.TINT] {
		return -1
	}
	switch n.Op() {
	case ir.OLEN, ir.OCAP:
		// The saved count is independent of later header changes.
		// A zero-width element supplies no bound on the count.
		t := n.(*ir.UnaryExpr).X.Type()
		if view(t) && t.Elem().Size() > 0 {
			return maxOwnedBytes / t.Elem().Size()
		}
		if t.IsString() {
			return maxOwnedBytes
		}
		return math.MaxInt64
	case ir.OMIN:
		limit := int64(math.MaxInt64)
		for _, v := range n.(*ir.CallExpr).Args {
			limit = min(limit, countLimit(v))
		}
		return limit
	case ir.OMAX:
		// One nonnegative argument establishes the lower bound.
		// Every argument must have a ceiling to keep a finite one.
		limit := int64(-1)
		unknown := false
		for _, v := range n.(*ir.CallExpr).Args {
			k := countLimit(v)
			unknown = unknown || k < 0
			limit = max(limit, k)
		}
		if unknown && limit >= 0 {
			return math.MaxInt64
		}
		return limit
	case ir.OADD:
		sum := n.(*ir.BinaryExpr)
		a, b := countLimit(sum.X), countLimit(sum.Y)
		if a < 0 || b < 0 || a > math.MaxInt64-b {
			return -1
		}
		return a + b
	case ir.OMUL:
		mul := n.(*ir.BinaryExpr)
		a, b := countLimit(mul.X), countLimit(mul.Y)
		if a < 0 || b < 0 || a != 0 && b > math.MaxInt64/a {
			return -1
		}
		return a * b
	}
	return bound(n, -1)
}

// Recover one immutable count from its declaration, including a
// simultaneous argument snapshot. A multi-result call is indivisible:
// only an ordinary list has a distinct expression for each name.
func (c *checker) savedCount(v ir.Node) ir.Node {
	x, ok := v.(*ir.Name)
	if !ok || x.Class != ir.PAUTO || x.Curfn != c.fn || x.IsClosureVar() || x.Type() != types.Types[types.TINT] {
		return nil
	}
	var rhs ir.Node
	switch as := x.Defn.(type) {
	case *ir.AssignStmt:
		if as.Def && as.X == x {
			rhs = as.Y
		}
	case *ir.AssignListStmt:
		if as.Def && as.Op() == ir.OAS2 && len(as.Lhs) == len(as.Rhs) {
			if i := slices.Index(as.Lhs, ir.Node(x)); i >= 0 {
				rhs = as.Rhs[i]
			}
		}
	}
	if rhs == nil || rhs.Type() != x.Type() || ir.Reassigned(x) {
		return nil
	}
	return rhs
}

// After 0 <= n && n <= m && m <= limit, either name is a valid
// allocation count on its own. Only import facts about immutable
// integer endpoints. A comparison against a slice header can expire.
func (c *checker) allocationRange(v ir.Node) (int64, int64) {
	lo, hi := c.integerBounds(v)
	if rhs := c.savedCount(v); rhs != nil {
		// The initializer bounds the saved value at its definition.
		// A later guard can narrow it further, even when the original
		// slice header has since changed.
		if k := c.initialCounts.bounds(rhs); k.high >= 0 {
			lo, hi = max(lo, k.low), min(hi, k.high)
		} else {
			if limit := countLimit(rhs); limit >= 0 {
				lo, hi = max(lo, 0), min(hi, limit)
			}
			// A ceiling alone loses the lower bound of a saved capacity.
			// Intersect it with facts about immutable operands.
			if low, high := c.expressionBounds(rhs); low >= 0 {
				lo, hi = max(lo, low), min(hi, high)
			}
		}
	}
	for _, pair := range c.limits {
		if pair.high == nil {
			continue
		}
		if pair.high == v {
			minimum, _ := c.integerBounds(pair.low)
			lo = max(lo, minimum)
		}
		if pair.low == v {
			_, maximum := c.integerBounds(pair.high)
			hi = min(hi, maximum)
		}
	}
	return lo, hi
}

// Require 0 <= length <= capacity and prove the byte product fits before
// admitting the allocation. A dominating comparison can order two names
// even when their individual intervals overlap.
func (c *checker) allocationBounds(length, capacity ir.Node, width int64) (extent, bool) {
	lo, hi := c.allocationRange(length)
	minCap, maxCap := c.allocationRange(capacity)
	if lo < 0 || lo > hi || minCap > maxCap || lo > maxCap ||
		maxCap != 0 && !validFixedSize(uint64(maxCap), uint64(width)) {
		return extent{}, false
	}
	if length != capacity && hi > minCap {
		x, y := c.stableIndex(length), c.stableIndex(capacity)
		if x == nil || y == nil || !slices.Contains(c.limits, sliceLimit{low: x, high: y}) {
			return extent{}, false
		}
	}
	return extent{lo, max(lo, minCap)}, true
}

// On the successful edge of make, its int length is nonnegative.
// Adding two nonnegative ints can overflow only to a negative int,
// so a successful allocation establishes the mathematical sum.
func (c *checker) allocationLength(n ir.Node) (*ir.Name, int64) {
	base, extra := splitOffset(c.boundExpr(n, ir.OADD))
	if base == nil {
		return nil, 0
	}
	return c.stableHeader(base), extra
}

func ownedMake(m *ir.MakeExpr) bool {
	_, large := largeSlice(m)
	length, _ := variableSlice(m)
	return large || length != nil || sizedSource(m) != nil
}

// A returned array must have independent storage even when small.
// Leave ordinary local stack placement unchanged in other functions.
func frameMake(m *ir.MakeExpr, transferred bool) bool {
	if ownedMake(m) {
		return true
	}
	if !transferred {
		return false
	}
	size, ok := constantMake(m)
	return ok && appendElement(m.Type().Elem()) && (size.capacity == 0 || validFixedSize(uint64(size.capacity), uint64(m.Type().Elem().Size())))
}

func lowerSizedSlice(m *ir.MakeExpr) *ir.CallExpr {
	pos := m.Pos()
	length, capacity := variableSlice(m)
	if size, fixed := constantMake(m); fixed {
		length = ir.NewInt(pos, size.length)
		capacity = ir.NewInt(pos, size.capacity)
	} else if length == nil {
		// Reading len of a named source twice has no side effects.
		src := sizedSource(m)
		capacity = typecheck.Expr(ir.NewUnaryExpr(pos, ir.OLEN, src))
		length = ir.NewInt(pos, 0)
		if m.Cap == nil {
			length = typecheck.Expr(ir.NewUnaryExpr(pos, ir.OLEN, src))
		}
	}
	elem := m.Type().Elem()
	makeSlice := typecheck.LookupRuntime("ownershipMakeSlice", elem)
	call := typecheck.Call(pos, makeSlice, ir.Nodes{length, capacity, ir.NewUintptr(pos, elem.Size())}, false).(*ir.CallExpr)
	call.SetType(m.Type())
	pkg := typecheck.Target
	if pkg.OwnershipSliceMakes == nil {
		pkg.OwnershipSliceMakes = make(map[*ir.CallExpr]*ir.MakeExpr)
	}
	pkg.OwnershipSliceMakes[call] = m
	return call
}

// Verify both header bounds and the allocation width after escape
// analysis. The frame verifier checks adoption and release separately.
func verifiedSizedSlice(call *ir.CallExpr, m *ir.MakeExpr) bool {
	if borrowRuntimeCall(call) != "ownershipMakeSlice" || len(call.Args) != 3 || call.GoDefer || call.IsDDD || len(call.Init()) != 0 || !types.Identical(call.Type(), m.Type()) {
		return false
	}
	length, capacity, width := call.Args[0], call.Args[1], call.Args[2]
	if len(length.Init()) != 0 || len(capacity.Init()) != 0 || len(width.Init()) != 0 || !width.Type().IsUintptr() || bound(width, -1) != m.Type().Elem().Size() {
		return false
	}
	if size, fixed := constantMake(m); fixed {
		return bound(length, -1) == size.length && bound(capacity, -1) == size.capacity
	}
	if n, k := variableSlice(m); n != nil {
		return length == n && capacity == k
	}
	src := sizedSource(m)
	isLength := func(v ir.Node) bool {
		n, ok := v.(*ir.UnaryExpr)
		return ok && n.Op() == ir.OLEN && n.X == src
	}
	return src != nil && isLength(capacity) && (m.Cap == nil && isLength(length) || m.Cap != nil && integerLiteral(length, 0))
}
