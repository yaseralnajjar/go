// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// lowerReduction eliminates the recursive edge of a pure integer fold:
//
//	if n <= 0 { return seed }
//	return term(n) op f(n-1)
//
// Integer addition and multiplication are associative and commutative even
// on overflow, as are the bitwise operations below. A constant seed and a
// non-faulting term let us accumulate in descent order in a single frame.
// Leave every other call cycle to the ordinary stack verifier.
func lowerReduction(entries *recursionIndex, fn *ir.Func) {
	sig := fn.Type()
	if !concreteBody(fn) || len(fn.Body) != 2 || sig.NumParams() != 1 || sig.NumResults() != 1 ||
		!sig.Param(0).Type.IsInteger() || !sig.Result(0).Type.IsInteger() {
		return
	}
	param, ok := sig.Param(0).Nname.(*ir.Name)
	base, okBase := fn.Body[0].(*ir.IfStmt)
	if !ok || !okBase || len(base.Body) != 1 || len(base.Else) != 0 || len(base.Init()) != 0 {
		return
	}
	test, ok := base.Cond.(*ir.BinaryExpr)
	if !ok || test.Op() != ir.OLE && test.Op() != ir.OEQ || test.X != param ||
		len(test.Init()) != 0 || !integerLiteral(test.Y, 0) {
		return
	}
	seed := singleReturn(base.Body[0])
	combine, ok := singleReturn(fn.Body[1]).(*ir.BinaryExpr)
	if seed == nil || !ir.IsConst(seed, constant.Int) || !ok {
		return
	}
	if !reductionOp(combine.Op()) {
		return
	}
	term, recur := combine.X, combine.Y
	if directTarget(term) == fn {
		term, recur = recur, term
	}
	if directTarget(recur) != fn || !integerTerm(term, func(x *ir.Name) bool { return x == param }) {
		return
	}
	call := recur.(*ir.CallExpr)
	if len(call.Init()) != 0 || len(call.Args) != 1 {
		return
	}
	step, ok := call.Args[0].(*ir.BinaryExpr)
	if !ok || step.Op() != ir.OSUB || step.X != param || !integerLiteral(step.Y, 1) || len(step.Init()) != 0 {
		return
	}
	// Range over a signed integer skips negative inputs. A zero-only
	// guard permits this transformation only for known nonnegative calls.
	if test.Op() == ir.OEQ && param.Type().IsSigned() && !entries.nonnegative(fn, 0, func(site recursionSite) bool {
		return site.call == call
	}) {
		return
	}

	pos := combine.Pos()
	acc := typecheck.TempAt(pos, fn, sig.Result(0).Type)
	body := ir.Nodes{
		ir.NewAssignOpStmt(pos, combine.Op(), acc, term),
		ir.NewAssignStmt(step.Pos(), param, step),
	}
	fn.Body = ir.Nodes{
		typecheck.Stmt(ir.NewAssignStmt(seed.Pos(), acc, seed)),
		typecheck.Stmt(ir.NewRangeStmt(pos, nil, nil, param, body, false)),
		typecheck.Stmt(ir.NewReturnStmt(pos, ir.Nodes{acc})),
	}
}

func singleReturn(n ir.Node) ir.Node {
	if ret, ok := n.(*ir.ReturnStmt); ok && len(ret.Results) == 1 && len(ret.Init()) == 0 && len(ret.Results[0].Init()) == 0 {
		return ret.Results[0]
	}
	return nil
}

func integerLiteral(n ir.Node, v int64) bool {
	return len(n.Init()) == 0 && ir.IsConst(n, constant.Int) && ir.IsSmallIntConst(n) && ir.Int64Val(n) == v
}

func reductionOp(op ir.Op) bool {
	switch op {
	case ir.OADD, ir.OMUL, ir.OAND, ir.OOR, ir.OXOR:
		return true
	}
	return false
}

func integerTerm(n ir.Node, allowed func(*ir.Name) bool) bool {
	return !ir.Any(n, func(x ir.Node) bool {
		if len(x.Init()) != 0 || x.Type() == nil || !x.Type().IsInteger() {
			return true
		}
		switch x.Op() {
		case ir.ONAME:
			return !allowed(x.(*ir.Name))
		case ir.OLITERAL, ir.OCONV, ir.OCONVNOP, ir.OADD, ir.OSUB, ir.OMUL, ir.OAND, ir.OANDNOT, ir.OOR, ir.OXOR, ir.ONEG, ir.OBITNOT:
			return false
		}
		return true
	})
}
