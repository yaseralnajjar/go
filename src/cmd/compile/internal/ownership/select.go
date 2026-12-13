// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A select with one communication and a default is a nonblocking try.
// In the checked scheduler only an exchange can suspend the current G.
// No other G can change readiness between the test and the exchange.
// Use a switch so a break exits the select and the usual ownership join
// accounts for both paths.
func (c *checker) trySelect(sel *ir.SelectStmt) ir.Node {
	if c.shared == nil || sel.Label != nil || len(sel.Cases) != 2 {
		reject(sel, "unsupported statement SELECT: expected one shared scalar communication and default")
		return sel
	}
	active, fallback := sel.Cases[0], sel.Cases[1]
	if active.Comm == nil {
		active, fallback = fallback, active
	}
	if active.Comm == nil || fallback.Comm != nil || len(active.Init()) != 0 || len(fallback.Init()) != 0 {
		reject(sel, "select requires one communication and default")
		return sel
	}
	pos := sel.Pos()
	body := ir.TakeInit(sel)
	var transfer, channel ir.Node
	var sending bool
	switch comm := active.Comm.(type) {
	case *ir.SendStmt:
		channel = comm.Chan
		if !scalar(channel.Type().Elem()) {
			reject(comm, "unsupported statement SELECT: expected a scalar send")
			return sel
		}
		if !c.shared[channel] || len(comm.Init()) != 0 {
			reject(comm, "select requires a direct send on the shared channel")
			return sel
		}
		// Go evaluates the send expression even if default wins.
		sending = true
		c.value(comm.Value)
		saved := typecheck.TempAt(comm.Pos(), c.fn, comm.Value.Type())
		body = append(body, typecheck.Stmt(ir.NewAssignStmt(comm.Pos(), saved, comm.Value)))
		comm.Value = saved
		transfer = comm
	case *ir.AssignListStmt:
		if comm.Op() != ir.OSELRECV2 || len(comm.Lhs) != 2 || len(comm.Rhs) != 1 {
			reject(comm, "select requires a scalar receive")
			return sel
		}
		recv, ok := comm.Rhs[0].(*ir.UnaryExpr)
		dst, named := comm.Lhs[0].(*ir.Name)
		if !ok || recv.Op() != ir.ORECV || !c.shared[recv.X] || !scalar(recv.Type()) || !named ||
			!ir.IsBlank(dst) && !types.Identical(dst.Type(), recv.Type()) {
			reject(comm, "select requires a named destination on the shared channel")
			return sel
		}
		channel = recv.X
		if !ir.IsBlank(comm.Lhs[1]) {
			comm.SetOp(ir.OAS2RECV)
			transfer = comm
			break
		}
		as := ir.NewAssignStmt(comm.Pos(), dst, recv)
		as.SetInit(ir.TakeInit(comm))
		as.Def = comm.Def
		if as.Def && !ir.IsBlank(dst) {
			dst.Defn = as
		}
		transfer = typecheck.Stmt(as)
	default:
		reject(sel, "unsupported select operation")
		return sel
	}
	ready := typecheck.TempAt(pos, c.fn, types.Types[types.TBOOL])
	test := typecheck.Call(pos, typecheck.LookupRuntime("ownershipChanReady"), ir.Nodes{typecheck.ConvNop(channel, types.Types[types.TUNSAFEPTR]), ir.NewBool(pos, sending)}, false)
	body = append(body, typecheck.Stmt(ir.NewAssignStmt(pos, ready, test)))
	sw := ir.NewSwitchStmt(pos, ready, []*ir.CaseClause{
		ir.NewCaseStmt(active.Pos(), ir.Nodes{ir.NewBool(pos, true)}, append(ir.Nodes{transfer}, active.Body...)),
		ir.NewCaseStmt(fallback.Pos(), nil, fallback.Body),
	})
	typecheck.Stmt(sw)
	c.switchStmt(sw)
	return typecheck.Stmt(ir.NewBlockStmt(pos, append(body, sw)))
}
