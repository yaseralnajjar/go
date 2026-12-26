// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"math"
)

// A fixed-rate encoder writes dst[k*i+j] for a range key i of src.
// Prove the entire interval via len(src) <= len(dst)/k. No product
// needs to be evaluated until it is known to fit.
const maxStride = 128

func strideSignature(fn *ir.Func) bool {
	sig := fn.Type()
	return types.IsExported(fn.Sym().Name) && sig.Recv() == nil && sig.NumParams() == 2 && prefixCandidate(fn) &&
		borrowFormal(sig.Param(1)) && view(sig.Param(1).Type) && scalar(sig.Param(1).Type.Elem())
}

func validStride(fn *ir.Func, fact ir.OwnershipSummary) bool {
	return strideSignature(fn) && fact.Stride >= 2 && fact.Stride <= maxStride && fact.Result == 0 &&
		fact.MinLength == 0 && fact.IntRange == nil && !fact.Unwinds && !readsParam(fact.ReadOnly, 0)
}

// Match either order of multiplication and an optional constant
// offset within the output block. The range proof supplies the key.
func strideIndex(n ir.Node) (key *ir.Name, width int64) {
	n, offset := splitOffset(n)
	mul, ok := n.(*ir.BinaryExpr)
	if !ok || mul.Op() != ir.OMUL || len(mul.Init()) != 0 || len(mul.X.Init()) != 0 || len(mul.Y.Init()) != 0 {
		return nil, 0
	}
	k, idx := mul.X, mul.Y
	if k.Op() == ir.ONAME {
		k, idx = idx, k
	}
	width = bound(k, -1)
	key, _ = idx.(*ir.Name)
	if key == nil || width < 2 || width > maxStride || offset >= width {
		return nil, 0
	}
	return key, width
}

// A leading store in a range over the second parameter establishes
// the required rate. Check every other access separately, including
// the identity of the corresponding range loop and both headers.
func recordStride(pkg *ir.Package, fn *ir.Func) {
	if !concreteDeclaration(fn) || !strideSignature(fn) {
		return
	}
	r, ok := fn.Body[0].(*ir.RangeStmt)
	if !ok || !r.Def || r.X != fn.Type().Param(1).Nname || len(r.Body) == 0 {
		return
	}
	as, ok := r.Body[0].(*ir.AssignStmt)
	if !ok || as.Def || len(as.Init()) != 0 {
		return
	}
	dst, ok := as.X.(*ir.IndexExpr)
	if !ok || dst.Op() != ir.OINDEX || dst.X != fn.Type().Param(0).Nname {
		return
	}
	key, width := strideIndex(dst.Index)
	if key == nil || key != r.Key || ir.Reassigned(dst.X.(*ir.Name)) || ir.Reassigned(r.X.(*ir.Name)) {
		return
	}
	fact := pkg.OwnershipSummaries[fn]
	if fact.Result != 0 || fact.MinLength != 0 || fact.ErrorResult || fact.AppendWriter || fact.Unwinds || fact.IntRange != nil {
		return
	}
	fact.Stride = uint64(width)
	saveSummary(pkg, fn, fact)
}

func strideGuard(fn *ir.Func, width uint64) ir.Node {
	pos := fn.Body[0].Pos()
	length := func(i int) ir.Node {
		return typecheck.Expr(ir.NewUnaryExpr(pos, ir.OLEN, fn.Type().Param(i).Nname.(*ir.Name)))
	}
	count := ir.NewBinaryExpr(pos, ir.ODIV, length(0), ir.NewInt(pos, int64(width)))
	short := ir.NewBinaryExpr(pos, ir.OGT, length(1), count)
	trap := typecheck.Call(pos, typecheck.LookupRuntime("ownershipFatal"), nil, false)
	return typecheck.Stmt(ir.NewIfStmt(pos, short, ir.Nodes{trap}, nil))
}

// Recognize both len(src) <= len(dst)/k and k*len(src) <= len(dst).
// The latter needs a separate overflow argument. Every admitted slice
// with a nonzero element size fits in maxOwnedBytes, even when its
// current length is unknown. A zero-sized element gives no such bound.
func (c *checker) scaledLength(v ir.Node, op ir.Op) (*ir.Name, int64) {
	n, ok := c.boundExpr(v, op).(*ir.BinaryExpr)
	if !ok || n.Op() != op || len(n.Init()) != 0 || n.Type() != types.Types[types.TINT] {
		return nil, 0
	}
	length, factor := n.X, n.Y
	if op == ir.OMUL && length.Op() == ir.OLITERAL {
		length, factor = factor, length
	}
	k := bound(factor, -1)
	if k < 2 || k > maxStride || len(factor.Init()) != 0 {
		return nil, 0
	}
	x := c.stableHeader(length)
	if x == nil || !view(x.Type()) || op == ir.OMUL && (x.Type().Elem().Size() <= 0 || k > math.MaxInt64/maxOwnedBytes) {
		return nil, 0
	}
	return x, k
}

// Split a nonnegative constant offset from an int expression. A
// narrowing conversion or an effectful operand needs its own proof.
func splitOffset(n ir.Node) (ir.Node, int64) {
	if n.Type() != types.Types[types.TINT] || len(n.Init()) != 0 {
		return nil, 0
	}
	if n.Op() != ir.OADD {
		return n, 0
	}
	add := n.(*ir.BinaryExpr)
	x, k := add.X, add.Y
	if x.Op() == ir.OLITERAL {
		x, k = k, x
	}
	offset := bound(k, -1)
	if offset < 0 || len(k.Init()) != 0 || len(x.Init()) != 0 {
		return nil, 0
	}
	return x, offset
}

func (c *checker) strideBounded(x *ir.Name, index ir.Node) bool {
	if len(c.lengthOrder) == 0 {
		return false
	}
	base, extra := splitOffset(index)
	if base == nil {
		return false
	}
	// A range key is strictly below the source length. The length
	// itself needs one more element. In both cases the comparison
	// proves the addition fits in int before the index is evaluated.
	if key, ok := base.(*ir.Name); ok {
		if src, ok := c.rangeBounds[key].(*ir.Name); ok && c.coversOffset(src, x, 1, extra) {
			return true
		}
	}
	if src := c.stableHeader(base); src != nil && extra < math.MaxInt64 {
		return c.coversOffset(src, x, 1, extra+1)
	}
	key, k := strideIndex(index)
	if key == nil {
		return false
	}
	src, ok := c.rangeBounds[key].(*ir.Name)
	return ok && c.covers(src, x, k)
}

// A lower bound on the input would reverse the proof. Use only exact
// counts, and never follow a variable across a change of its header.
func exactSliceLength(n ir.Node) int64 {
	if x, ok := n.(*ir.Name); ok {
		as, ok := x.Defn.(*ir.AssignStmt)
		if !ok || !as.Def || as.X != x || x.IsClosureVar() || x.Class != ir.PAUTO || ir.Reassigned(x) {
			return -1
		}
		n = as.Y
	}
	if n == nil || len(n.Init()) != 0 {
		return -1
	}
	switch v := n.(type) {
	case *ir.CompLitExpr:
		if v.Op() == ir.OSLICELIT {
			return v.Len
		}
	case *ir.MakeExpr:
		if v.Op() == ir.OMAKESLICE {
			return bound(v.Len, -1)
		}
	case *ir.SliceExpr:
		lo, hi := bound(v.Low, 0), bound(v.High, -1)
		if lo >= 0 && hi >= lo {
			return hi - lo
		}
	default:
		if n.Op() == ir.ONIL {
			return 0
		}
	}
	return -1
}

func (c *checker) checkStride(call *ir.CallExpr, fn *ir.Func, width uint64, deferred bool) {
	if !deferred && len(call.Args) == 2 {
		dst, src := call.Args[0], call.Args[1]
		source, _ := src.(*ir.Name)
		target, _ := dst.(*ir.Name)
		if n := exactSliceLength(src); c.covers(source, target, int64(width)) || n >= 0 && n <= c.minimumLength(dst)/int64(width) {
			c.contractCalls[call] = contractProof{target: fn, argument: dst, source: src}
			return
		}
	}
	reject(call, "cannot prove destination length for fixed-rate writer")
}
