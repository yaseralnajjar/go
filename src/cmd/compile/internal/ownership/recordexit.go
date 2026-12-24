// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// The verifier permits only structured control flow. Every path of a
// value-returning method must supply its own results, even for a copy
// read from another package.
func recordReturns(body ir.Nodes) bool {
	if len(body) != 0 {
		switch n := body[len(body)-1].(type) {
		case *ir.ReturnStmt:
			return true
		case *ir.BlockStmt:
			return recordReturns(n.List)
		case *ir.ForStmt:
			// A break in a nested loop does not exit this one.
			return n.Cond == nil && !recordBreak(n.Body) && ir.Any(n, func(x ir.Node) bool { return x.Op() == ir.ORETURN })
		case *ir.IfStmt:
			return recordReturns(n.Body) && recordReturns(n.Else)
		}
	}
	return false
}

func recordBreak(body ir.Nodes) bool {
	for _, stmt := range body {
		switch n := stmt.(type) {
		case *ir.BranchStmt:
			if n.Op() == ir.OBREAK {
				return true
			}
		case *ir.IfStmt:
			if recordBreak(n.Body) || recordBreak(n.Else) {
				return true
			}
		case *ir.BlockStmt:
			if recordBreak(n.List) {
				return true
			}
		}
	}
	return false
}

// A bare return reads the named outputs at this point in the
// method. Both the join and the single-exit expansion use this view.
func recordReturnValues(fn *ir.Func, ret *ir.ReturnStmt) ir.Nodes {
	if len(ret.Results) != 0 || fn.Type().NumResults() == 0 {
		return ret.Results
	}
	var out ir.Nodes
	for _, f := range fn.Type().Results() {
		if f.Sym == nil {
			return nil
		}
		out.Append(f.Nname.(*ir.Name))
	}
	return out
}

// Join verified method exits before substitution. Results go to private
// slots, so a store to the caller's destination cannot change a later
// result. Guard the suffix after a possible return instead of copying
// the caller or duplicating the suffix on each path.
func joinRecordReturns(fn *ir.Func) bool {
	if !ir.Any(fn, func(n ir.Node) bool {
		_, ret := n.(*ir.ReturnStmt)
		return ret && n != fn.Body[len(fn.Body)-1]
	}) {
		return false
	}
	pos := fn.Pos()
	var body, results ir.Nodes
	slot := func(t *types.Type) *ir.Name {
		as := ir.NewAssignStmt(pos, nil, nil)
		var x *ir.Name
		if view(t) {
			x = emptySliceSlot(fn, as, t)
		} else {
			as.Y = ir.NewZero(pos, t)
			x = bindOwnerSlot(fn, as, t)
		}
		body.Append(typecheck.Stmt(as))
		return x
	}
	done := slot(types.Types[types.TBOOL])
	for _, f := range fn.Type().Results() {
		results.Append(slot(f.Type))
	}
	stmts := joinFrameExits(fn.Body, done, func(n *ir.ReturnStmt, out ir.Nodes) ir.Nodes {
		values := recordReturnValues(fn, n)
		if call := resultInvocation(values); call != nil {
			values = bindRecordCall(fn, call, &out)
		}
		for j, result := range values {
			// The private slot starts nil and only one exit runs.
			if view(result.Type()) && plainNil(result) {
				continue
			}
			out.Append(typecheck.Stmt(ir.NewAssignStmt(n.Pos(), results[j], result)))
		}
		return out
	})
	body.Append(stmts...)
	body.Append(typecheck.Stmt(ir.NewReturnStmt(fn.Endlineno, results)))
	fn.Body = body
	return true
}

// joinFrameExits replaces returns in a structured frame with stores and
// continues at the end of the frame. The caller supplies a fresh false
// flag and checks that all returns are in blocks, conditionals or loops.
func joinFrameExits(body ir.Nodes, done *ir.Name, save func(*ir.ReturnStmt, ir.Nodes) ir.Nodes) ir.Nodes {
	var rewrite func(ir.Nodes) (ir.Nodes, bool)
	rewrite = func(list ir.Nodes) (ir.Nodes, bool) {
		for i, stmt := range list {
			var exits bool
			switch n := stmt.(type) {
			case *ir.ReturnStmt:
				out := list[:i:i]
				out = save(n, out)
				out.Append(typecheck.Stmt(ir.NewAssignStmt(n.Pos(), done, ir.NewBool(n.Pos(), true))))
				return out, true
			case *ir.BlockStmt:
				n.List, exits = rewrite(n.List)
			case *ir.ForStmt:
				// On return, leave each enclosing loop before its post or
				// condition can execute again. Ordinary continues still run
				// the post, including those in nested loops.
				n.Body, exits = rewrite(n.Body)
				if exits {
					stop := ir.NewBranchStmt(n.Pos(), ir.OBREAK, nil)
					n.Body.Append(typecheck.Stmt(ir.NewIfStmt(n.Pos(), done, ir.Nodes{stop}, nil)))
				}
			case *ir.IfStmt:
				// When one branch always exits, the other is the only
				// predecessor of the suffix. Keep the condition on that
				// edge so the ordinary flow analysis can use its bounds.
				if len(n.Else) == 0 && i+1 < len(list) && recordReturns(n.Body) {
					n.Body, _ = rewrite(n.Body)
					n.Else, _ = rewrite(list[i+1:])
					return list[: i+1 : i+1], true
				}
				var other bool
				n.Body, exits = rewrite(n.Body)
				n.Else, other = rewrite(n.Else)
				exits = exits || other
			}
			if exits {
				if i+1 == len(list) {
					return list, true
				}
				tail, _ := rewrite(list[i+1:])
				cond := ir.NewUnaryExpr(stmt.Pos(), ir.ONOT, done)
				guard := ir.NewIfStmt(stmt.Pos(), cond, tail, nil)
				return append(list[:i+1:i+1], typecheck.Stmt(guard)), true
			}
		}
		return list, false
	}
	stmts, _ := rewrite(body)
	return stmts
}
