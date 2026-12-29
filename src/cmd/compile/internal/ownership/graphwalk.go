// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// Resolve a traversal only if each iteration selects a different
// object and the condition eventually evaluates to false. Each
// cursor must reach a new object. Revisiting one invalidates this
// proof even if some payloads differ.
//
// Scalar effects remain ordinary Go statements, in iteration order.
// Do not duplicate declarations, captures, jumps or hidden operands.
func (f *graphFrame) walk(loop *ir.ForStmt) {
	if len(loop.Init()) != 1 || loop.Label != nil || loop.Cond == nil {
		f.fail(loop)
		return
	}
	init, ok := loop.Init()[0].(*ir.AssignStmt)
	if !ok || !init.Def || init.Y == nil {
		f.fail(loop)
		return
	}
	cursor := recordLocal(f.fn, init)
	step, ok := loop.Post.(*ir.AssignStmt)
	if cursor == nil || !cursor.Type().IsPtr() || !graphRecord(cursor.Type()) || cursor.Defn != init || !recordDecl(init, cursor) ||
		!ok || step.X != cursor || step.Def || len(step.Init()) != 0 || step.Y == nil {
		f.fail(loop)
		return
	}
	f.assign(cursor, init.Y, ir.OAS)
	if f.bad != nil {
		return
	}
	for _, stmt := range loop.Body {
		switch n := stmt.(type) {
		case *ir.AssignOpStmt:
		case *ir.AssignStmt:
			if n.Def || n.Y == nil {
				f.fail(n)
				return
			}
		case *ir.CallExpr:
			if n.Op() != ir.OPRINT && n.Op() != ir.OPRINTLN && n.Op() != ir.OCALLFUNC {
				f.fail(n)
				return
			}
		default:
			f.fail(stmt)
			return
		}
		if !f.touches(stmt) || anyWithHidden(stmt, func(n ir.Node) bool {
			return len(n.Init()) != 0 || n.Op() == ir.OCLOSURE || n.Op() == ir.ODCL
		}) {
			f.fail(stmt)
			return
		}
	}
	visited := make(map[*graphObject]bool)
	cost := recordCost(loop)
	for f.bad == nil {
		clear(f.reads)
		more, known := graphTruth(f.expr(loop.Cond))
		if !known {
			f.fail(loop.Cond)
			return
		}
		if !more {
			return
		}
		current := f.vars[cursor].object
		if current == nil || visited[current] || f.budget < cost {
			f.conflict(loop, "graph traversal requires a finite path of distinct objects within the projection budget")
			return
		}
		visited[current] = true
		f.budget -= cost
		for _, stmt := range loop.Body {
			clear(f.reads)
			if op := f.statement(ir.DeepCopy(stmt.Pos(), stmt)); op != nil {
				f.prefix = append(f.prefix, op)
			}
			if f.bad != nil {
				return
			}
		}
		clear(f.reads)
		f.assign(cursor, step.Y, ir.OAS)
	}
}
