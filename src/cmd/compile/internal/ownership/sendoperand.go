// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// When a select needs temporary owners, capture deadlines in the same
// operand sequence. Keep the original duration type until checking, then
// replace its private slot with the absolute monotonic deadline.
type selectDeadlines map[*ir.Name]*ir.Name

// A send transfers its payload only after evaluation completes. Stage
// the operands before discovering suspension sites, so every fresh
// result has a private destination on which to install a shutdown guard.
// Select operands share one scope in their original evaluation order.
func stageSendOperands(fn *ir.Func, deadlines selectDeadlines) []*ir.CallExpr {
	t := temporaryOwners{fn: fn, deadlines: deadlines}
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		switch n := stmt.(type) {
		case *ir.SendStmt:
			if freshSend(t.fn, n) {
				// A private queue and its sends share a lexical scope.
				return append(t.saveSend(n), n)
			}
		case *ir.SelectStmt:
			if body := t.selectSends(n); body != nil {
				return ir.Nodes{typecheck.Stmt(ir.NewBlockStmt(n.Pos(), append(body, n)))}
			}
		}
		return nil
	})
	return t.factories
}

// Give each fresh payload a stable slot until the select commits.
// The caller encloses the slots and select in a single scope, so losing
// operands are released even on a break, early return or cancellation.
func (t *temporaryOwners) selectSends(sel *ir.SelectStmt) ir.Nodes {
	if len(sel.Init()) != 0 {
		return nil
	}
	fresh := false
	for _, cc := range sel.Cases {
		if len(cc.Init()) != 0 {
			return nil
		}
		send, ok := cc.Comm.(*ir.SendStmt)
		if !ok {
			continue
		}
		if len(send.Init()) != 0 || send.Chan.Op() != ir.ONAME || !handoffElement(send.Value.Type()) && !fixedSlice(send.Value.Type()) {
			return nil
		}
		if !wordValue(send.Value.Type()) && send.Value.Op() != ir.ONAME {
			if !freshSend(t.fn, send) {
				return nil
			}
			fresh = true
		}
	}
	if !fresh {
		return nil
	}

	// selectCase checks that all channel operands are stable handles.
	// Evaluate scalar sends too, in source order. Receive destinations
	// stay in their chosen arm.
	var body ir.Nodes
	for _, cc := range sel.Cases {
		if call := selectTimer(cc); call != nil {
			body.Append(t.save(&call.Args[0]))
			t.deadlines[call.Args[0].(*ir.Name)] = typecheck.TempAt(call.Pos(), t.fn, types.Types[types.TUINT64])
		} else if send, ok := cc.Comm.(*ir.SendStmt); ok {
			if wordValue(send.Value.Type()) {
				body.Append(t.save(&send.Value))
			} else if send.Value.Op() != ir.ONAME {
				body = append(body, t.saveSend(send)...)
			}
		}
	}
	return body
}

func freshSend(fn *ir.Func, send *ir.SendStmt) bool {
	if len(send.Init()) != 0 || send.Chan.Op() != ir.ONAME {
		return false
	}
	v := send.Value
	if !fixedSlice(v.Type()) {
		return freshPayload(fn, v)
	}
	// Stage a projected header at its evaluation point as well.
	// The transfer still names the original allocation record.
	if !frameScheduler(fn) || len(v.Init()) != 0 {
		return false
	}
	switch x := v.(type) {
	case *ir.SliceExpr:
		return sliceProjection(x) != nil
	case *ir.MakeExpr:
		return frameMake(x, true)
	case *ir.UnaryExpr:
		return x.Op() == ir.ORECV && x.X.Op() == ir.ONAME && x.X != send.Chan
	}
	return nilSlice(v) || temporaryOwner(v) != nil
}

// A fresh payload can be placed in a new owner slot before transfer.
// The ordinary assignment checks still have to prove the result of a call.
func freshPayload(fn *ir.Func, v ir.Node) bool {
	if !pointer(v.Type()) || v.Type().Elem().Size() == 0 {
		return false
	}
	switch v.Op() {
	case ir.ONEW:
		return len(v.Init()) == 0
	case ir.OPTRLIT:
		return literalInitializer(v) != nil
	case ir.OADDR:
		return newInitializer(fn, v) != nil
	case ir.OCALLFUNC:
		return freshPointerCall(v.(*ir.CallExpr), true)
	}
	return false
}

func (t *temporaryOwners) saveSend(send *ir.SendStmt) ir.Nodes {
	as := t.bind(send.Value)
	send.Value = as.X
	if fixedSlice(as.X.Type()) {
		if nilSlice(as.Y) {
			// Use the same empty record as a zero-valued local.
			as.Def, as.Y, as.X.(*ir.Name).Defn = false, nil, nil
		}
		return ir.Nodes{as}
	}
	if init := initializedNew(t.fn, as); init != nil {
		return init
	}
	return ir.Nodes{as}
}
