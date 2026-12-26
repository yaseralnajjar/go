// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// presenceGuard evaluates the condition on a failed receive or lookup.
// subject is the Boolean status (false) or a missing map value (nil).
// The only permitted operations on that path are tests of the subject
// and their negations. Every other operand must be short-circuited.
//
// On success, tests lists the remaining operands in evaluation order.
// The result on failure tells the caller which branch cannot use the
// value. No part of the condition is rewritten or evaluated eagerly.
func presenceGuard(cond, subject ir.Node) (tests ir.Nodes, failure, ok bool) {
	if len(cond.Init()) != 0 {
		return nil, false, false
	}
	switch cond.Op() {
	case ir.ONAME:
		return nil, false, cond == subject && subject.Type().IsBoolean()
	case ir.OEQ, ir.ONE:
		n := cond.(*ir.BinaryExpr)
		x, y := n.X, n.Y
		if y == subject {
			x, y = y, x
		}
		if x != subject || len(x.Init()) != 0 || len(y.Init()) != 0 {
			return nil, false, false
		}
		switch {
		case x.Type().IsPtr() && ir.IsNil(y):
			return nil, n.Op() == ir.OEQ, true
		case x.Type().IsBoolean() && ir.IsConst(y, constant.Bool):
			return nil, ir.BoolVal(y) == (n.Op() == ir.ONE), true
		}
	case ir.ONOT:
		tests, failure, ok = presenceGuard(cond.(*ir.UnaryExpr).X, subject)
		return tests, !failure, ok
	case ir.OANDAND, ir.OOROR:
		n := cond.(*ir.LogicalExpr)
		tests, failure, ok = presenceGuard(n.X, subject)
		if ok && failure == (n.Op() == ir.OOROR) {
			return append(tests, n.Y), failure, true
		}
	}
	return nil, false, false
}

// A branch condition, assignment to a plain name or single return
// can be evaluated into a temporary without moving any other operand.
func testOperand(stmt ir.Node) *ir.Node {
	if cond, ok := stmt.(*ir.IfStmt); ok {
		return &cond.Cond
	}
	return valueOperand(stmt)
}

// Negation changes the result, not which inputs are evaluated.
// Replace only the logical subexpression, leaving outer negations intact.
func logicalOperand(slot *ir.Node) *ir.Node {
	for slot != nil && *slot != nil && len((*slot).Init()) == 0 {
		switch n := (*slot).(type) {
		case *ir.LogicalExpr:
			return slot
		case *ir.UnaryExpr:
			if n.Op() == ir.ONOT {
				slot = &n.X
				continue
			}
		}
		break
	}
	return nil
}

// Walk conditional operands in source order. No call or bounds
// check from one operand can be hoisted into another.
func logicalTerms(stmt ir.Node, visit func(*ir.Node)) *ir.Node {
	root := logicalOperand(testOperand(stmt))
	if root == nil {
		return nil
	}
	var walk func(*ir.Node)
	walk = func(x *ir.Node) {
		if sub := logicalOperand(x); sub != nil {
			n := (*sub).(*ir.LogicalExpr)
			walk(&n.X)
			walk(&n.Y)
			return
		}
		visit(x)
	}
	walk(root)
	return root
}

// Keep the right operand on its original edge. The statement visitor
// will give each side its own temporary scope. A panic in either side
// cannot commit the enclosing assignment.
func splitLogical(fn *ir.Func, slot *ir.Node) ir.Nodes {
	root := *slot
	result := typecheck.TempAt(root.Pos(), fn, root.Type())
	var body ir.Nodes
	storeLogical(&body, result, root)
	typecheck.Stmts(body)
	*slot = result
	return body
}

// Every completed operand leaves one boolean and no outstanding
// argument loans. Reuse one private slot, even for long chains. Walking
// the whole tree here avoids rescanning its left prefix at each level.
func storeLogical(body *ir.Nodes, result *ir.Name, v ir.Node) {
	pos := v.Pos()
	if len(v.Init()) == 0 {
		switch n := v.(type) {
		case *ir.LogicalExpr:
			storeLogical(body, result, n.X)
			var cond ir.Node = result
			if n.Op() == ir.OOROR {
				cond = ir.NewUnaryExpr(pos, ir.ONOT, result)
			}
			var right ir.Nodes
			storeLogical(&right, result, n.Y)
			body.Append(ir.NewIfStmt(pos, cond, right, nil))
			return
		case *ir.UnaryExpr:
			if n.Op() == ir.ONOT {
				storeLogical(body, result, n.X)
				v = ir.NewUnaryExpr(pos, ir.ONOT, result)
			}
		}
	}
	body.Append(ir.NewAssignStmt(pos, result, v))
}

// A conditional loop evaluates its test once on entry and once after
// each completed post statement. Represent the test as a branch at the
// head of the body so its failure edges are visible to the frame audit.
// Keep the original loop and post, including labeled continue targets.
func loopTest(loop *ir.ForStmt) *ir.IfStmt {
	return exitUnless(loop.Cond)
}

func exitUnless(cond ir.Node) *ir.IfStmt {
	pos := cond.Pos()
	stop := ir.NewBranchStmt(pos, ir.OBREAK, nil)
	return ir.NewIfStmt(pos, cond, nil, ir.Nodes{stop})
}

// Keep a conjunction as a sequence of guards when a call in the test
// expands to several statements. A temporary for the whole condition
// would hide the bounds established by earlier operands from both the
// expanded call and the loop body.
func loopGuards(cond ir.Node) ir.Nodes {
	var guards ir.Nodes
	var add func(ir.Node)
	add = func(test ir.Node) {
		if e, ok := test.(*ir.LogicalExpr); ok && e.Op() == ir.OANDAND && len(e.Init()) == 0 {
			add(e.X)
			add(e.Y)
			return
		}
		guards.Append(typecheck.Stmt(exitUnless(test)))
	}
	add(cond)
	return guards
}

func (c *checker) guardLoop(loop *ir.ForStmt) {
	if loop.Cond == nil || len(c.signals) == 0 {
		return
	}
	if ir.Any(loop.Cond, func(v ir.Node) bool { return c.signals.value(directTarget(v)) }) {
		loop.Body.Prepend(typecheck.Stmt(loopTest(loop)))
		loop.Cond = nil
	}
}
