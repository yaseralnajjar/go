// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A fault can leave this frame only along a proven return edge. A fresh
// owner uses nil for that edge. It must never recover locally into a nil
// result, since the caller treats every normal return as non-nil.
func (c *checker) handlesFault() bool {
	if c.frame != nil {
		return false
	}
	if c.signals.owner(c.fn) {
		return !c.canRecover
	}
	return (c.canRecover || c.signals[c.fn] != nil) && copyResults(c.fn.Type())
}

func arithmeticFault(op ir.Op, x, y ir.Node) bool {
	if !x.Type().IsInteger() || y.Op() != ir.ONAME {
		return false
	}
	switch op {
	case ir.ODIV, ir.OMOD:
		return true
	case ir.OLSH, ir.ORSH:
		return y.Type().IsSigned()
	}
	return false
}

// faultOperand is shared by call-graph planning and statement lowering.
// Only names and literals can occur between the check and the operation.
// No user call, yield or effectful index may intervene.
func faultOperand(stmt ir.Node) ir.Node {
	stable := func(x ir.Node) bool {
		return x != nil && len(x.Init()) == 0 && (x.Op() == ir.ONAME || x.Op() == ir.OLITERAL)
	}
	var v ir.Node
	switch n := stmt.(type) {
	case *ir.AssignOpStmt:
		if stable(n.X) && n.X.Op() == ir.ONAME && stable(n.Y) && arithmeticFault(n.AsOp, n.X, n.Y) {
			return n
		}
	case *ir.AssignStmt:
		switch n.X.Op() {
		case ir.ONAME:
			v = n.Y
		case ir.OINDEX:
			// The store must leave the original element intact on failure.
			if stable(n.Y) {
				v = n.X
			}
		}
	case *ir.ReturnStmt:
		if len(n.Results) == 1 {
			v = n.Results[0]
		}
	}
	if v == nil || len(v.Init()) != 0 {
		return nil
	}
	switch n := v.(type) {
	case *ir.BinaryExpr:
		if stable(n.X) && stable(n.Y) && arithmeticFault(n.Op(), n.X, n.Y) {
			return n
		}
	case *ir.IndexExpr:
		if n.Op() == ir.OINDEX && stable(n.X) && stable(n.Index) && scalar(n.Type()) &&
			(n.X.Type().IsArray() || n.X.Type().IsString() || view(n.X.Type())) {
			return n
		}
	case *ir.SliceExpr:
		if n.Op() == ir.OSLICESTR && stable(n.X) && n.Max == nil && (n.High != nil || n.Low != nil) &&
			(n.Low == nil || stable(n.Low)) && (n.High == nil || stable(n.High)) {
			return n
		}
	}
	return nil
}

// Unsigned comparison at full width also detects negative signed
// indices, including those originally narrower than an int.
func invalidIndex(idx *ir.IndexExpr) ir.Node {
	pos := idx.Pos()
	width := types.Types[types.TUINT64]
	length := typecheck.Expr(ir.NewUnaryExpr(pos, ir.OLEN, idx.X))
	return ir.NewBinaryExpr(pos, ir.OGE, typecheck.Conv(idx.Index, width), typecheck.Conv(length, width))
}

// guardFault exposes the exceptional edge before committing a single store
// or result. Leave other checks to Go and the linker's runtime-dependency
// check. Only expand a compound assignment when reading its destination
// again cannot repeat an effect.
func (c *checker) guardFault(stmt ir.Node) ir.Node {
	if !c.handlesFault() {
		return stmt
	}
	v := faultOperand(stmt)
	if v == nil {
		return stmt
	}
	if n, ok := v.(*ir.AssignOpStmt); ok {
		rhs := ir.NewBinaryExpr(n.Pos(), n.AsOp, n.X, n.Y)
		as := ir.NewAssignStmt(n.Pos(), n.X, rhs)
		as.SetInit(ir.TakeInit(n))
		stmt = typecheck.Stmt(as)
		v = as.Y
	}
	pos := v.Pos()
	// Convert both sides at full width. A negative signed index compares
	// greater than every possible Go length, including on a narrow input.
	unsigned := func(x ir.Node) ir.Node { return typecheck.Conv(x, types.Types[types.TUINT64]) }
	length := func(x ir.Node) ir.Node {
		return unsigned(typecheck.Expr(ir.NewUnaryExpr(pos, ir.OLEN, x)))
	}
	var invalid ir.Node
	switch n := v.(type) {
	case *ir.BinaryExpr:
		switch n.Op() {
		case ir.ODIV, ir.OMOD:
			invalid = ir.NewBinaryExpr(pos, ir.OEQ, n.Y, ir.NewZero(pos, n.Y.Type()))
			n.SetBounded(true)
		case ir.OLSH, ir.ORSH:
			invalid = ir.NewBinaryExpr(pos, ir.OLT, n.Y, ir.NewZero(pos, n.Y.Type()))
			// Nonnegative counts are legal even above the operand width.
			n.Y = typecheck.Conv(n.Y, n.Y.Type().ToUnsigned())
		}
	case *ir.IndexExpr:
		invalid = invalidIndex(n)
		n.SetBounded(true)
	case *ir.SliceExpr:
		if n.High != nil {
			invalid = ir.NewBinaryExpr(pos, ir.OGT, unsigned(n.High), length(n.X))
		}
		if n.Low != nil {
			hi := length(n.X)
			if n.High != nil {
				hi = unsigned(n.High)
			}
			bad := ir.NewBinaryExpr(pos, ir.OGT, unsigned(n.Low), hi)
			if invalid == nil {
				invalid = bad
			} else {
				invalid = ir.NewLogicalExpr(pos, ir.OOROR, invalid, bad)
			}
		}
		n.SetBounded(true)
	}
	guard := typecheck.Stmt(ir.NewIfStmt(pos, invalid, c.unwind(v), nil))
	stmt.(ir.InitNode).PtrInit().Append(guard)
	return stmt
}

// Range keys recorded by indexFacts are nonnegative and never reassigned.
// Preserve Go's result for counts at or above the operand width by only
// changing signedness, without marking the shift itself bounded.
func (c *checker) shiftCount(op ir.Op, count ir.Node) ir.Node {
	if op == ir.OLSH || op == ir.ORSH {
		if x, ok := count.(*ir.Name); ok && x.Type().IsSigned() && c.rangeBounds[x] != nil {
			return typecheck.Conv(x, x.Type().ToUnsigned())
		}
	}
	return count
}
