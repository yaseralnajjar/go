// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// guardRead exposes the exceptional edge before committing a single store
// or result. Only names and constants can occur between the check and the
// read. The same goroutine cannot yield, change the header or re-evaluate
// an effectful index in that interval. Leave other checks to Go and the
// linker's runtime-dependency check.
func (c *checker) guardRead(stmt ir.Node) {
	if !c.canRecover || c.frame != nil || !copyResults(c.fn.Type()) {
		return
	}
	var v ir.Node
	switch n := stmt.(type) {
	case *ir.AssignStmt:
		if n.X.Op() != ir.ONAME {
			return
		}
		v = n.Y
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
	stable := func(x ir.Node) bool {
		return x != nil && len(x.Init()) == 0 && (x.Op() == ir.ONAME || x.Op() == ir.OLITERAL)
	}
	// Convert both sides at full width. A negative signed index compares
	// greater than every possible Go length, including on a narrow input.
	unsigned := func(x ir.Node) ir.Node { return typecheck.Conv(x, types.Types[types.TUINT64]) }
	length := func(x ir.Node) ir.Node {
		return unsigned(typecheck.Expr(ir.NewUnaryExpr(pos, ir.OLEN, x)))
	}
	var invalid ir.Node
	switch n := v.(type) {
	case *ir.IndexExpr:
		if n.Op() != ir.OINDEX || !stable(n.X) || !stable(n.Index) || !scalar(n.Type()) || n.Assigned ||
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
