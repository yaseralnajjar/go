// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"internal/abi/ownershipabi"
)

// The adapter omits bounds checks on capture arrays. Check the
// subscript against the actual unsigned interval test, including the
// subtraction that rejects logical IDs below this site.
func workerOffset(n ir.Node, id *ir.Name, base int64) bool {
	sub, ok := n.(*ir.BinaryExpr)
	return ok && sub.Op() == ir.OSUB && len(sub.Init()) == 0 && sub.Type() == types.Types[types.TINT] &&
		sub.X == id && bound(sub.Y, -1) == base && len(sub.Y.Init()) == 0
}

func workerInterval(n ir.Node, id *ir.Name, base, count int64) bool {
	test, ok := n.(*ir.BinaryExpr)
	if !ok || len(test.Init()) != 0 || id == nil || id.Type() != types.Types[types.TINT] ||
		base < 1 || count < 1 || count > ownershipabi.MaxWorkers || len(test.Y.Init()) != 0 {
		return false
	}
	if count == 1 {
		return test.Op() == ir.OEQ && test.X == id && bound(test.Y, -1) == base
	}
	conv, ok := test.X.(*ir.ConvExpr)
	return ok && test.Op() == ir.OLT && bound(test.Y, -1) == count && conv.Type() == types.Types[types.TUINT] &&
		(conv.Op() == ir.OCONV || conv.Op() == ir.OCONVNOP) && len(conv.Init()) == 0 && workerOffset(conv.X, id, base)
}

// Replay the site and field layout in source order. An unused tail of
// a variable range still belongs to that site. Never let a later target
// observe its storage or use its channel handles.
func (w *workerPlan) validAdapter(adapter *ir.Func, id *ir.Name) bool {
	body := adapter.Body
	if id != nil {
		if len(body) != len(w.sites)+2 || borrowRuntimeCall(body[len(body)-1]) != "ownershipFatal" {
			return false
		}
		load, ok := body[0].(*ir.AssignStmt)
		if !ok || load.X != id || !id.AutoTemp() || id.Addrtaken() || borrowRuntimeCall(load.Y) != "ownershipWorkerID" {
			return false
		}
		body = body[1 : len(body)-1]
	} else if len(w.sites) != 1 || len(body) != 1 || w.sites[0].count != 1 {
		return false
	}
	base, field := int64(1), 0
	for i, site := range w.sites {
		if site.base != base || site.field != field || (site.count > 1) != (site.index != nil) {
			return false
		}
		n := body[i]
		if id != nil {
			arm, ok := n.(*ir.IfStmt)
			if !ok || len(arm.Init()) != 0 || len(arm.Else) != 0 || len(arm.Body) != 2 || arm.Body[1].Op() != ir.ORETURN ||
				!workerInterval(arm.Cond, id, base, site.count) {
				return false
			}
			n = arm.Body[0]
		}
		call, ok := n.(*ir.CallExpr)
		if !ok || call.Op() != ir.OCALLFUNC || call.Fun != site.target || call.GoDefer || len(call.Init()) != 0 {
			return false
		}
		if !w.validWorkerArgs(call.Args, &site, id) {
			return false
		}
		field += len(WorkerParams(site.target.Func)) - len(site.slots)
		base += site.count
	}
	return w.captures == nil || field == w.captures.Type().NumFields()
}

func workerHandle(arg ir.Node, slot int) bool {
	conv, ok := arg.(*ir.ConvExpr)
	if !ok || conv.Op() != ir.OCONVNOP || len(conv.Init()) != 0 || borrowRuntimeCall(conv.X) != "ownershipSharedChan" {
		return false
	}
	handle := conv.X.(*ir.CallExpr)
	if len(handle.Args) != 3 || len(handle.Init()) != 0 || handle.GoDefer || slot < 0 || slot >= ownershipabi.MaxChannels {
		return false
	}
	for i, want := range [...]int64{int64(slot), 0, 0} {
		if len(handle.Args[i].Init()) != 0 || bound(handle.Args[i], -1) != want {
			return false
		}
	}
	return true
}

func (w *workerPlan) validWorkerArgs(args ir.Nodes, site *workerSite, id *ir.Name) bool {
	if site.dictionary != nil {
		if len(args) == 0 || args[0] != site.dictionary {
			return false
		}
		args = args[1:]
	}
	if len(args) != len(WorkerParams(site.target.Func)) || len(args) < len(site.slots) {
		return false
	}
	for j, slot := range site.slots {
		if !workerHandle(args[j], slot) {
			return false
		}
	}
	for i, arg := range args[len(site.slots):] {
		field := site.field + i
		if site.count > 1 {
			sub, ok := arg.(*ir.IndexExpr)
			if !ok || !sub.Bounded() || len(sub.Init()) != 0 || !workerOffset(sub.Index, id, site.base) ||
				!sub.X.Type().IsArray() || sub.X.Type().NumElem() != site.count {
				return false
			}
			arg = sub.X
		}
		sel, ok := arg.(*ir.SelectorExpr)
		if !ok || sel.Op() != ir.ODOT || len(sel.Init()) != 0 || sel.X != w.captures ||
			w.captures == nil || field >= w.captures.Type().NumFields() || sel.Selection != w.captures.Type().Field(field) {
			return false
		}
	}
	return true
}
