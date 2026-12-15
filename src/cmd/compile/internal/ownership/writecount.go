// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"slices"

	"cmd/compile/internal/ir"
)

// Remove only the immediately following invalid-count panic, after
// proving that every result is in [0,len(s)], including for empty input.
// Preserve the call and all of its effects.
func proveWriteCounts(fn *ir.Func) {
	for i := 1; i < len(fn.Body); i++ {
		guard, ok := fn.Body[i].(*ir.IfStmt)
		if !ok || len(guard.Init()) != 0 || len(guard.Else) != 0 || len(guard.Body) != 1 {
			continue
		}
		bad, ok := guard.Cond.(*ir.LogicalExpr)
		if !ok || bad.Op() != ir.OOROR || len(bad.Init()) != 0 {
			continue
		}
		as, ok := fn.Body[i-1].(*ir.AssignListStmt)
		if !ok || !as.Def || as.Op() != ir.OAS2 || len(as.Lhs) != 2 {
			continue
		}
		n, ok := as.Lhs[0].(*ir.Name)
		if !ok || n.Defn != as || n.Class != ir.PAUTO || n.Curfn != fn || n.Addrtaken() || ir.Reassigned(n) {
			continue
		}
		call := errorTuple(as.Rhs)
		if call == nil || len(call.Args) != 2 {
			continue
		}
		s, ok := call.Args[1].(*ir.Name)
		if !ok || !(s.Type().IsString() || view(s.Type())) || s.Curfn != fn || s.Addrtaken() || s.IsClosureVar() || ir.Reassigned(s) {
			continue
		}
		lo, left := bad.X.(*ir.BinaryExpr)
		hi, right := bad.Y.(*ir.BinaryExpr)
		if !left || lo.Op() != ir.OLT || len(lo.Init()) != 0 || lo.X != n || !integerLiteral(lo.Y, 0) ||
			!right || hi.Op() != ir.OGT || len(hi.Init()) != 0 || hi.X != n || !currentLength(hi.Y, s) {
			continue
		}
		fail, ok := guard.Body[0].(*ir.UnaryExpr)
		if !ok || fail.Op() != ir.OPANIC || len(fail.Init()) != 0 {
			continue
		}
		msg, ok := fail.X.(*ir.ConvExpr)
		if !ok || msg.Op() != ir.OCONVIFACE || len(msg.Init()) != 0 || !ir.IsConst(msg.X, constant.String) || len(msg.X.Init()) != 0 {
			continue
		}
		if boundedWriter(call) {
			fn.Body = slices.Delete(fn.Body, i, i+1)
		}
	}
}

// A specialized wrapper may pass its string unchanged or make one
// []byte copy. The receiver may mutate those bytes but cannot change
// the caller's header. Both paths must forward the exact result pair.
func boundedWriter(call *ir.CallExpr) bool {
	fn := errorTarget(call)
	if fn == nil {
		return false
	}
	if fn.Type().Recv() != nil {
		return methodCountBound(fn) == countAnyLength
	}
	if !concreteBody(fn) || fn.Type().NumParams() != 2 || len(fn.Body) > 2 {
		return false
	}
	s, _ := fn.Type().Param(1).Nname.(*ir.Name)
	if s == nil || !s.Type().IsString() || s.Addrtaken() || ir.Reassigned(s) {
		return false
	}
	arg := s
	if len(fn.Body) == 2 {
		as, ok := fn.Body[0].(*ir.AssignStmt)
		if !ok || !as.Def {
			return false
		}
		x, ok := as.X.(*ir.Name)
		if !ok || x.Defn != as || x.Curfn != fn || x.Class != ir.PAUTO || x.Addrtaken() || ir.Reassigned(x) {
			return false
		}
		conv, ok := as.Y.(*ir.ConvExpr)
		if !ok || conv.Op() != ir.OSTR2BYTES || conv.X != s || len(conv.Init()) != 0 {
			return false
		}
		arg = x
	}
	ret, ok := fn.Body[len(fn.Body)-1].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 {
		return false
	}
	next := errorTuple(ret.Results)
	return next != nil && len(next.Args) == 2 && next.Args[1] == arg && methodCountBound(errorTarget(next)) == countAnyLength
}
