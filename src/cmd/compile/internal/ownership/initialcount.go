// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"math"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A size interval is nonnegative. A negative high endpoint means that
// no proof is available, including when intermediate arithmetic can wrap.
type sizeInterval struct{ low, high int64 }
type initialCounts map[ir.Node]sizeInterval

func exactSize(n int64) sizeInterval { return sizeInterval{n, n} }

func stringSize(fn *ir.Func, v ir.Node) sizeInterval {
	v = ir.StaticValue(v)
	if ir.IsConst(v, constant.String) {
		return exactSize(int64(len(ir.StringVal(v))))
	}
	r := typecheck.Target.OwnershipSummaries[fn].IntRange
	if r != nil && r.StringBytes && v == fn.Type().Param(r.Param).Nname && !ir.Reassigned(v.(*ir.Name)) {
		return sizeInterval{0, r.High}
	}
	return exactSize(-1)
}

func initialCount(fn *ir.Func, read *ir.UnaryExpr) sizeInterval {
	x, ok := read.X.(*ir.Name)
	if !ok || x.Curfn != fn || x.Addrtaken() || x.IsClosureVar() {
		return exactSize(-1)
	}
	if x.Class == ir.PPARAM && x.Type().IsString() {
		return stringSize(fn, x)
	}
	if zeroSliceLocal(x) {
		return exactSize(0)
	}
	as, ok := x.Defn.(*ir.AssignStmt)
	if x.Class != ir.PAUTO || !ok || !as.Def || as.X != x || as.Y == nil {
		return exactSize(-1)
	}
	if read.Op() == ir.OLEN && x.Type().IsString() {
		return stringSize(fn, as.Y)
	}
	if m, ok := as.Y.(*ir.MakeExpr); ok && m.Op() == ir.OMAKESLICE {
		if read.Op() == ir.OCAP && m.Cap != nil {
			return exactSize(bound(m.Cap, -1))
		}
		return exactSize(bound(m.Len, -1))
	}
	return exactSize(-1)
}

// A local can change after the read, including in a loop consuming
// a string. Check each occurrence against all its incoming definitions.
func initialAllocationCounts(fn *ir.Func, converted ir.NameSet) initialCounts {
	if !ir.Any(fn, func(n ir.Node) bool {
		m, ok := n.(*ir.MakeExpr)
		if !ok {
			return false
		}
		x, _ := variableSlice(m)
		return x != nil
	}) {
		return nil
	}
	counts := make(initialCounts)
	reads := make(map[ir.Node]*flowPoint)
	ir.Visit(fn, func(n ir.Node) {
		v, ok := n.(*ir.UnaryExpr)
		if !ok || v.Op() != ir.OLEN && v.Op() != ir.OCAP {
			return
		}
		if _, seen := counts[n]; seen {
			delete(reads, n)
			return
		}
		if x, ok := v.X.(*ir.Name); ok && v.Op() == ir.OCAP && converted.Has(x) {
			return
		}
		if k := initialCount(fn, v); k.high >= 0 {
			counts[n] = k
			reads[n] = nil
		}
	})
	if len(reads) == 0 {
		return nil
	}
	r := new(valueFlow).graph(fn, reads)
	if r == nil {
		return nil
	}
	for n := range counts {
		at := reads[n]
		x := n.(*ir.UnaryExpr).X.(*ir.Name)
		as, _ := x.Defn.(*ir.AssignStmt)
		if at == nil || r.blocked[x] || x.Class == ir.PAUTO && !r.initialHeader(at, x, as) {
			delete(counts, n)
		}
	}
	return counts
}

// Evaluate bounds over the original operations. Never replace their
// evaluation or assume that an intermediate result fits in an int.
func (counts initialCounts) bounds(v ir.Node) sizeInterval {
	if len(v.Init()) != 0 || v.Type() != types.Types[types.TINT] {
		return exactSize(-1)
	}
	if k, ok := counts[v]; ok {
		return k
	}
	switch v.Op() {
	case ir.OLEN, ir.OCAP:
		// A changing header loses its initial length. Its physical
		// size still bounds each individual read. Use the full int
		// range when its element width supplies no tighter bound.
		return sizeInterval{0, countLimit(v)}
	case ir.OADD, ir.OSUB, ir.OMUL, ir.ODIV:
		op := v.(*ir.BinaryExpr)
		a, b := counts.bounds(op.X), counts.bounds(op.Y)
		if a.high < 0 || b.high < 0 {
			return exactSize(-1)
		}
		switch {
		case v.Op() == ir.OADD && a.high <= math.MaxInt64-b.high:
			return sizeInterval{a.low + b.low, a.high + b.high}
		case v.Op() == ir.OSUB && a.low >= b.high:
			return sizeInterval{a.low - b.high, a.high - b.low}
		case v.Op() == ir.OMUL && (b.high == 0 || a.high <= math.MaxInt64/b.high):
			return sizeInterval{a.low * b.low, a.high * b.high}
		case v.Op() == ir.ODIV && b.low > 0:
			return sizeInterval{a.low / b.high, a.high / b.low}
		}
		return exactSize(-1)
	}
	return exactSize(bound(v, -1))
}

// A string builder can reserve space proportional to its input, e.g.
// make([]byte, 0, 3*len(s)/2). Infer the largest input interval on
// which every intermediate and the final byte count fit. Widening the
// interval can only weaken this proof. The ordinary allocation checker
// independently checks the entire function under the inferred bound.
func builderInputRange(fn *ir.Func) *ir.OwnershipRange {
	var result *ir.OwnershipRange
	for _, stmt := range fn.Body {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || !as.Def {
			continue
		}
		m, ok := as.Y.(*ir.MakeExpr)
		if !ok {
			continue
		}
		_, capacity := variableSlice(m)
		if capacity == nil {
			continue
		}
		v := ir.StaticValue(capacity)
		counts := make(initialCounts)
		index := -1
		ir.Visit(v, func(n ir.Node) {
			if n.Op() != ir.OLEN {
				return
			}
			x := n.(*ir.UnaryExpr).X
			if !x.Type().IsString() {
				return
			}
			if i := rangeParam(fn, x); i >= 0 && (i == index || index < 0) {
				index = i
				counts[n] = sizeInterval{}
			}
		})
		if index < 0 || result != nil && result.Param != index {
			continue
		}
		fits := func(limit int64) bool {
			for n := range counts {
				counts[n] = sizeInterval{0, limit}
			}
			k := counts.bounds(v).high
			return k == 0 || k > 0 && validFixedSize(uint64(k), uint64(m.Type().Elem().Size()))
		}
		low, high := int64(0), int64(maxOwnedBytes)
		if fits(high) || !fits(low) {
			continue
		}
		for high-low > 1 {
			mid := low + (high-low)/2
			if fits(mid) {
				low = mid
			} else {
				high = mid
			}
		}
		if result == nil || low < result.High {
			result = &ir.OwnershipRange{Param: index, High: low, StringBytes: true}
		}
	}
	return result
}
