// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
)

// statementLists visits only complete statements in lexical scopes.
// An initializer, condition, loop post, go or defer has a different
// evaluation point and must be checked separately.
func statementLists(n ir.Node, visit func(*ir.Nodes)) {
	switch n := n.(type) {
	case *ir.Func:
		visit(&n.Body)
	case *ir.BlockStmt:
		visit(&n.List)
	case *ir.IfStmt:
		visit(&n.Body)
		visit(&n.Else)
	case *ir.ForStmt:
		visit(&n.Body)
	case *ir.RangeStmt:
		visit(&n.Body)
	case *ir.CaseClause:
		visit(&n.Body)
	case *ir.CommClause:
		visit(&n.Body)
	}
}

// visitStatements visits exactly the statements that rewriteStatements
// can replace. Use it when a transformation needs a separate proof pass.
func visitStatements(fn *ir.Func, visit func(ir.Node)) {
	ir.Visit(fn, func(n ir.Node) {
		statementLists(n, func(list *ir.Nodes) {
			for _, stmt := range *list {
				visit(stmt)
			}
		})
	})
}

// A path through a branch or a loop must not carry a borrow past
// cleanup of its owner. The declaration of the owner must enclose
// the declaration of the borrower, even if both are in a loop.
type lexicalScope struct {
	parent   *lexicalScope
	arm      *ir.IfStmt // branch entering this scope, if any
	repeated bool       // a loop can re-enter this block
}

func (s *lexicalScope) contains(inner *lexicalScope) bool {
	for ; inner != nil; inner = inner.parent {
		if s == inner {
			return true
		}
	}
	return false
}

// Only complete statements in lexical lists can introduce a root or
// selector. In particular a loop initializer and a select receive have
// different lifetimes from declarations in their bodies.
func (s *lexicalScope) walk(body ir.Nodes, visit func(ir.Node, *lexicalScope)) {
	s.walkBindings(body, false, visit)
}

// After receive lowering the winning arm owns its incoming value from
// entry until the arm ends. Analyses of ordinary statement lists must
// still skip the communication itself.
func (s *lexicalScope) walkBindings(body ir.Nodes, receives bool, visit func(ir.Node, *lexicalScope)) {
	for _, n := range body {
		visit(n, s)
		nested := func(list *ir.Nodes) {
			if len(*list) != 0 {
				arm, _ := n.(*ir.IfStmt)
				child := lexicalScope{parent: s, arm: arm, repeated: s.repeated || n.Op() == ir.OFOR || n.Op() == ir.ORANGE}
				child.walkBindings(*list, receives, visit)
			}
		}
		switch n := n.(type) {
		case *ir.SwitchStmt:
			for _, c := range n.Cases {
				nested(&c.Body)
			}
		case *ir.SelectStmt:
			for _, c := range n.Cases {
				arm := lexicalScope{parent: s, repeated: s.repeated}
				if receives {
					if as, ok := c.Comm.(*ir.AssignStmt); ok && as.Def && as.Y != nil && as.Y.Op() == ir.ORECV {
						visit(as, &arm)
					}
				}
				arm.walkBindings(c.Body, receives, visit)
			}
		default:
			statementLists(n, nested)
		}
	}
}

func statementSlot(parent, expr ir.Node) *ir.Node {
	var slot *ir.Node
	statementLists(parent, func(list *ir.Nodes) {
		if i := slices.Index(*list, expr); i >= 0 {
			slot = &(*list)[i]
		}
	})
	return slot
}

// rewriteStatements splices replacements into the same lexical list.
// Returning nil keeps the original statement and its evaluation point.
func rewriteStatements(fn *ir.Func, rewrite func(ir.Node) ir.Nodes) {
	lower := func(list *ir.Nodes) {
		var out ir.Nodes
		start := 0
		for i, stmt := range *list {
			replacement := rewrite(stmt)
			if len(replacement) == 0 {
				continue
			}
			out = append(out, (*list)[start:i]...)
			out = append(out, replacement...)
			start = i + 1
		}
		if out != nil {
			*list = append(out, (*list)[start:]...)
		}
	}
	ir.Visit(fn, func(n ir.Node) { statementLists(n, lower) })
}
