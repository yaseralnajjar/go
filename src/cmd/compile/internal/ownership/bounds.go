// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Expand only local scalar compound assignments. Their destination is
// stable, so reading it a second time cannot repeat a side effect.
func (c *checker) expandArithmetic(stmt ir.Node) ir.Node {
	n, ok := stmt.(*ir.AssignOpStmt)
	if !ok || !c.canRecover || n.X.Op() != ir.ONAME || !n.X.Type().IsInteger() || n.Y.Op() != ir.ONAME {
		return stmt
	}
	switch n.AsOp {
	case ir.ODIV, ir.OMOD, ir.OLSH, ir.ORSH:
		rhs := ir.NewBinaryExpr(n.Pos(), n.AsOp, n.X, n.Y)
		as := ir.NewAssignStmt(n.Pos(), n.X, rhs)
		as.SetInit(ir.TakeInit(n))
		return typecheck.Stmt(as)
	}
	return stmt
}

// guardFault exposes the exceptional edge before committing a single store
// or result. Only names and constants can occur between the check and the
// operation. The goroutine cannot yield, change operands or re-evaluate
// an effectful index in that interval. Leave other checks to Go and the
// linker's runtime-dependency check.
func (c *checker) guardFault(stmt ir.Node) {
	if !c.canRecover || c.frame != nil || !copyResults(c.fn.Type()) {
		return
	}
	stable := func(x ir.Node) bool {
		return x != nil && len(x.Init()) == 0 && (x.Op() == ir.ONAME || x.Op() == ir.OLITERAL)
	}
	var v ir.Node
	switch n := stmt.(type) {
	case *ir.AssignStmt:
		switch n.X.Op() {
		case ir.ONAME:
			v = n.Y
		case ir.OINDEX:
			// The RHS must have no effects, including a possible panic.
			// A failed store must leave the original element intact.
			if !stable(n.Y) {
				return
			}
			v = n.X
		default:
			return
		}
	case *ir.ReturnStmt:
		if len(n.Results) != 1 {
			return
		}
		v = n.Results[0]
	default:
		return
	}
	if v == nil || len(v.Init()) != 0 {
		return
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
		if !stable(n.X) || !stable(n.Y) || !n.Type().IsInteger() || n.Y.Op() != ir.ONAME {
			return
		}
		switch n.Op() {
		case ir.ODIV, ir.OMOD:
			invalid = ir.NewBinaryExpr(pos, ir.OEQ, n.Y, ir.NewZero(pos, n.Y.Type()))
			n.SetBounded(true)
		case ir.OLSH, ir.ORSH:
			if !n.Y.Type().IsSigned() {
				return
			}
			invalid = ir.NewBinaryExpr(pos, ir.OLT, n.Y, ir.NewZero(pos, n.Y.Type()))
			// A large nonnegative shift is legal. Do not set Bounded,
			// which would also assert a bound on the shift width.
			n.Y = typecheck.Conv(n.Y, n.Y.Type().ToUnsigned())
		default:
			return
		}
	case *ir.IndexExpr:
		if n.Op() != ir.OINDEX || !stable(n.X) || !stable(n.Index) || !scalar(n.Type()) ||
			!(n.X.Type().IsArray() || n.X.Type().IsString() || view(n.X.Type())) {
			return
		}
		invalid = ir.NewBinaryExpr(pos, ir.OGE, unsigned(n.Index), length(n.X))
		n.SetBounded(true)
	case *ir.SliceExpr:
		if n.Op() != ir.OSLICESTR || !stable(n.X) || n.Max != nil ||
			n.Low != nil && !stable(n.Low) || n.High != nil && !stable(n.High) {
			return
		}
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
		if invalid == nil {
			return
		}
		n.SetBounded(true)
	default:
		return
	}
	guard := typecheck.Stmt(ir.NewIfStmt(pos, invalid, c.unwind(v), nil))
	stmt.(ir.InitNode).PtrInit().Append(guard)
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
