// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Bind the result of a direct call before testing its identity. The
// other operand must be nil or a package error. Sentinel validation and
// error inference still have to certify both sides after expansion.
func errorOperand(slot *ir.Node) *ir.Node {
	for slot != nil && *slot != nil && len((*slot).Init()) == 0 {
		switch n := (*slot).(type) {
		case *ir.UnaryExpr:
			if n.Op() != ir.ONOT {
				return nil
			}
			slot = &n.X
		case *ir.BinaryExpr:
			if n.Op() != ir.OEQ && n.Op() != ir.ONE {
				return nil
			}
			x, y := &n.X, &n.Y
			if (*y).Op() == ir.OCALLFUNC {
				x, y = y, x
			}
			call, ok := (*x).(*ir.CallExpr)
			if !ok || call.Type() != types.ErrorType || !directErrorCall(call) || len((*y).Init()) != 0 {
				return nil
			}
			if ir.IsNil(*y) {
				return x
			}
			if v, ok := (*y).(*ir.Name); ok && v.Class == ir.PEXTERN && v.Type() == types.ErrorType {
				return x
			}
			return nil
		default:
			return nil
		}
	}
	return nil
}

// A trailing error-producing call must run before the return commits
// any values. Bind it separately only when every preceding result is
// a stable read. Earlier calls and potentially trapping expressions
// must retain their original evaluation order.
func bindTrailingError(fn *ir.Func, ret *ir.ReturnStmt) ir.Nodes {
	n := len(ret.Results) - 1
	if n < 1 {
		return nil
	}
	call, _ := ret.Results[n].(*ir.CallExpr)
	if !directErrorCall(call) || call.Type() != types.ErrorType || messageCall(call) != nil {
		return nil
	}
	for _, v := range ret.Results[:n] {
		if len(v.Init()) != 0 || v.Op() != ir.ONAME && v.Op() != ir.OLITERAL || !plainResult(v.Type()) || !stableInput(v) {
			return nil
		}
	}
	return bindErrorOperand(fn, ret, &ret.Results[n])
}

func bindErrorOperands(fn *ir.Func) {
	if !ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OCALLFUNC && n.Type() == types.ErrorType }) {
		return
	}
	// Split only expressions with a checked call operand. In particular,
	// a method that updates a field must not run on a bypass edge.
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		if len(stmt.Init()) != 0 {
			return nil
		}
		found := false
		root := logicalTerms(stmt, func(v *ir.Node) { found = found || errorOperand(v) != nil })
		if !found {
			return nil
		}
		return append(splitLogical(fn, root), stmt)
	})
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		if len(stmt.Init()) != 0 {
			return nil
		}
		return bindErrorOperand(fn, stmt, errorOperand(testOperand(stmt)))
	})
}

func bindErrorOperand(fn *ir.Func, stmt ir.Node, slot *ir.Node) ir.Nodes {
	if slot == nil {
		return nil
	}
	as := ir.NewAssignStmt((*slot).Pos(), nil, *slot)
	*slot = bindOwnerSlot(fn, as, types.ErrorType)
	return ir.Nodes{typecheck.Stmt(as), stmt}
}
