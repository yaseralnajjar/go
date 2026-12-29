// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

func declarationsOnly(init ir.Nodes) bool {
	for _, v := range init {
		if _, ok := v.(*ir.Decl); !ok || len(v.Init()) != 0 {
			return false
		}
	}
	return true
}

func stableSendChannel(fn *ir.Func, send *ir.SendStmt) bool {
	ch, ok := send.Chan.(*ir.Name)
	return ok && ch.Curfn == fn && (ch.Class == ir.PPARAM || ch.Class == ir.PAUTO) && !ch.Addrtaken() && !ch.IsClosureVar()
}

// Both call graph discovery and result staging need the same proof.
// A direct call already has a statement for its cancellation guard.
// For nested calls, retain the entire evaluation order or none of it.
// In particular, an unsupported later argument may observe an earlier
// argument before any of the surrounding expression is evaluated.
func cancellationOperands(fn *ir.Func, stmt ir.Node) (direct *ir.CallExpr, nested []*ir.CallExpr, early []*ir.Node) {
	direct = cancellableCall(fn, stmt)
	o := operandOrder{calls: &nested}
	var ok bool
	if direct != nil {
		ok = o.arguments(direct)
	} else if loop, isLoop := stmt.(*ir.ForStmt); isLoop {
		ok = o.collect(&loop.Cond)
	} else {
		if !declarationsOnly(stmt.Init()) {
			return nil, nil, nil
		}
		switch n := stmt.(type) {
		case *ir.CallExpr:
			ok = eagerCall(n) && o.arguments(n)
		case *ir.SendStmt:
			ok = stableSendChannel(fn, n) && o.collect(&n.Value)
		default:
			ok = o.collectScalarStatement(stmt)
		}
	}
	if !ok {
		return direct, nil, nil
	}
	return direct, nested, o.early
}

// Evaluate calls around a suspension in Go order. Ordinary loads and
// arithmetic remain in their original expression. Each completed call
// stores into a private scalar, so shutdown cannot partially commit an
// assignment or start the next call.
func (r *cancelResults) stageOperands(fn *ir.Func, stmt ir.Node) ir.Nodes {
	_, nested, early := cancellationOperands(fn, stmt)
	if !slices.ContainsFunc(nested, func(call *ir.CallExpr) bool { return r.fields[directTarget(call)] != nil }) {
		return nil
	}
	if loop, ok := stmt.(*ir.ForStmt); ok {
		// The list visitor will stage the new branch after each post,
		// including when reached by a labeled continue.
		loop.Body.Prepend(typecheck.Stmt(loopTest(loop)))
		loop.Cond = nil
		return nil
	}
	var before ir.Nodes
	for _, slot := range early {
		if _, ok := (*slot).(*ir.LogicalExpr); ok {
			// Only the first term is in this list. rewriteStatements
			// visits the other terms on their original branch edges.
			body := splitLogical(fn, slot)
			if first := r.stageOperands(fn, body[0]); len(first) != 0 {
				body = append(first, body[1:]...)
			}
			before = append(before, body...)
			continue
		}
		value := *slot
		tmp := typecheck.TempAt(value.Pos(), fn, value.Type())
		before.Append(typecheck.Stmt(ir.NewAssignStmt(value.Pos(), tmp, value)))
		*slot = tmp
	}
	return append(before, stmt)
}
