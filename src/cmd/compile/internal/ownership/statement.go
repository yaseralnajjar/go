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
