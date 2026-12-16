// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// guardHead separates the first test of a short-circuit chain from
// the terms it guards. In ok && a && b, both a and b require ok.
// In !ok || a || b, both require !ok to be false. Do not look through
// an initializer or a change of operator on the left spine.
func guardHead(test ir.Node) (ir.Node, ir.Nodes) {
	var rest ir.Nodes
	op := test.Op()
	for (op == ir.OANDAND || op == ir.OOROR) && test.Op() == op && len(test.Init()) == 0 {
		n := test.(*ir.LogicalExpr)
		rest.Append(n.Y)
		test = n.X
	}
	slices.Reverse(rest)
	return test, rest
}

// statusGuard matches the success edge of a comma-ok operation. All
// remaining operands must require success, as in ok && pred(p) or
// !ok || !pred(p). In the second form success reaches the else arm.
func statusGuard(cond, status ir.Node) (tests ir.Nodes, inverted, ok bool) {
	head, tests := guardHead(cond)
	if len(head.Init()) != 0 {
		return nil, false, false
	}
	inverted = head.Op() == ir.ONOT
	if inverted {
		head = head.(*ir.UnaryExpr).X
	}
	if head != status || len(tests) != 0 && inverted != (cond.Op() == ir.OOROR) {
		return nil, false, false
	}
	return tests, inverted, true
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
	pos := loop.Cond.Pos()
	stop := ir.NewBranchStmt(pos, ir.OBREAK, nil)
	return ir.NewIfStmt(pos, loop.Cond, nil, ir.Nodes{stop})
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
