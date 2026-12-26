// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// A scheduling decision may inspect a private scalar or the length of
// a private header. It never reads the backing storage or evaluates
// an argument expression early.
type workInput struct {
	name  *ir.Name
	scale uint32
}

func workType(t *types.Type) bool {
	return t.IsInteger() || t.IsString() || view(t)
}

func validWork(sig *types.Type, w ir.OwnershipWork) bool {
	if w.Work > parallelWork || w.WorkScale > parallelWork {
		return false
	}
	if w.WorkParam == 0 {
		return w.WorkScale == 0
	}
	params := sig.RecvParams()
	return w.WorkScale != 0 && w.WorkParam > 0 && w.WorkParam <= len(params) && workType(params[w.WorkParam-1].Type)
}

// A local body has its estimate before the final ownership summaries
// are installed. Imported code can only contribute a checked summary.
func (cost workEstimates) target(call *ir.CallExpr) ir.OwnershipWork {
	fn := staticTarget(call)
	if work, ok := cost[fn]; ok {
		return work
	}
	return typecheck.Target.OwnershipSummaries[fn].OwnershipWork
}

// Find the input available at statement entry. In particular, do not
// walk through a conditional expression, an initializer or a call with
// its own evaluation effects to discover a count.
func (cost workEstimates) input(fn *ir.Func, stmt ir.Node) workInput {
	var operand ir.Node
	var units int64
	switch n := stmt.(type) {
	case *ir.RangeStmt:
		if !listRangeDecls(n) {
			return workInput{}
		}
		operand, units = n.X, cost.body(n.Body)
	case *ir.ForStmt:
		operand = workLimit(n)
		if operand == nil {
			return workInput{}
		}
		units = cost.body(n.Body) + cost.estimate(n.Cond)
	default:
		call := workCall(stmt)
		if call == nil {
			return workInput{}
		}
		w := cost.target(call)
		if w.WorkParam == 0 || w.WorkParam > len(call.Args) {
			return workInput{}
		}
		operand, units = call.Args[w.WorkParam-1], int64(w.WorkScale)
	}
	if length, ok := operand.(*ir.UnaryExpr); ok && length.Op() == ir.OLEN && len(length.Init()) == 0 {
		operand = length.X
	}
	x, ok := operand.(*ir.Name)
	if !ok || x.Curfn != fn || x.Class != ir.PAUTO && x.Class != ir.PPARAM || x.IsClosureVar() || x.Addrtaken() || x.AutoTemp() || !workType(x.Type()) {
		return workInput{}
	}
	return workInput{x, uint32(min(parallelWork, max(1, units)))}
}

func workCall(stmt ir.Node) *ir.CallExpr {
	switch n := stmt.(type) {
	case *ir.AssignStmt:
		x, ok := n.X.(*ir.Name)
		if !ok || len(n.Init()) != 0 && !recordDecl(n, x) {
			return nil
		}
		stmt = n.Y
	case *ir.ReturnStmt:
		if len(n.Init()) != 0 || len(n.Results) != 1 {
			return nil
		}
		stmt = n.Results[0]
	}
	call, ok := stmt.(*ir.CallExpr)
	if !ok || call.Op() != ir.OCALLFUNC || len(call.Init()) != 0 || call.GoDefer || call.DeferAt != nil || len(call.KeepAlive) != 0 {
		return nil
	}
	return call
}

// Count a unit counter starting at zero. LoopProgress separately
// decides whether a backedge needs a poll.
func workLimit(loop *ir.ForStmt) ir.Node {
	if len(loop.Init()) != 1 {
		return nil
	}
	def, ok := loop.Init()[0].(*ir.AssignStmt)
	if !ok || !def.Def || def.Y == nil || !integerLiteral(def.Y, 0) {
		return nil
	}
	step, ok := loop.Post.(*ir.AssignOpStmt)
	if !ok || step.X != def.X || step.AsOp != ir.OADD || !integerLiteral(step.Y, 1) {
		return nil
	}
	test, ok := loop.Cond.(*ir.BinaryExpr)
	if !ok || len(test.Init()) != 0 {
		return nil
	}
	var limit ir.Node
	if test.Op() == ir.OLT && test.X == def.X {
		limit = test.Y
	}
	if test.Op() == ir.OGT && test.Y == def.X {
		limit = test.X
	}
	if limit == def.X {
		return nil
	}
	return limit
}

// Keep the largest per-unit estimate that is expressible in the
// caller. Receiver numbering agrees with a direct method expression.
func (w workInput) record(fn *ir.Func, work *ir.OwnershipWork) {
	if w.name == nil || w.name.Class != ir.PPARAM || w.scale <= work.WorkScale || ir.Reassigned(w.name) {
		return
	}
	for i, f := range fn.Type().RecvParams() {
		if f.Nname == w.name {
			work.WorkParam, work.WorkScale = i+1, w.scale
			return
		}
	}
}

// Compare against ceil(threshold / scale) so that the generated code
// never multiplies a dynamic count. Widen with the original signedness.
// A negative count means zero iterations, including for named integers.
func (w workInput) guard(pos src.XPos, request ir.Node) ir.Node {
	var count ir.Node = w.name
	switch {
	case !count.Type().IsInteger():
		count = typecheck.Expr(ir.NewUnaryExpr(pos, ir.OLEN, count))
	case count.Type().IsSigned():
		count = typecheck.Conv(count, types.Types[types.TINT64])
	default:
		count = typecheck.Conv(count, types.Types[types.TUINT64])
	}
	threshold := int64(1 + (parallelWork-1)/w.scale)
	enough := ir.NewBinaryExpr(pos, ir.OGE, count, ir.NewInt(pos, threshold))
	return typecheck.Stmt(ir.NewIfStmt(pos, enough, ir.Nodes{request}, nil))
}
