// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// A pure forwarding parent contributes no synchronization of its own.
// The caller can launch the same leaves from the saved arguments. Keep
// at least one unconditional edge, so each record has a nonempty group.
// A guard must be total: moving a panic, channel operation or read of
// mutable state to the caller could change the program.
func forwardingGroup(fn *ir.Func, p childLaunch) (ir.Nodes, bool) {
	n := len(p.sites)
	if n < 2 || p.count != int64(n) || len(fn.Body) != n || fn.Pragma != 0 {
		return nil, false
	}
	var guards ir.Nodes
	mandatory := false
	for i, edge := range p.sites {
		if edge.stmt == nil || edge.snapshot {
			return nil, false
		}
		if fn.Body[i] == edge.stmt {
			mandatory = true
			continue
		}
		branch, ok := fn.Body[i].(*ir.IfStmt)
		if !ok || n > 63 || len(branch.Init()) != 0 || len(branch.Else) != 0 ||
			len(branch.Body) != 1 || branch.Body[0] != edge.stmt ||
			!branch.Cond.Type().IsBoolean() || !groupOperand(fn, branch.Cond) {
			return nil, false
		}
		if guards == nil {
			guards = make(ir.Nodes, n)
		}
		// The original body can be lowered before its caller.
		guards[i] = ir.DeepCopy(src.NoXPos, branch.Cond)
	}
	return guards, mandatory
}

// childTarget has already excluded address-taking and reassignment.
// Skip channel parameters, which have handles instead of record fields.
func groupField(fn *ir.Func, name *ir.Name) int {
	field := 0
	for _, param := range WorkerParams(fn) {
		if !param.Type.IsChan() {
			if param.Nname == name {
				return field
			}
			field++
		}
	}
	return -1
}

func groupOperand(fn *ir.Func, n ir.Node) bool {
	if len(n.Init()) != 0 || !n.Type().IsInteger() && !n.Type().IsBoolean() {
		return false
	}
	switch n := n.(type) {
	case *ir.BasicLit:
		return true
	case *ir.Name:
		return n.Class == ir.PPARAM && n.Curfn == fn && groupField(fn, n) >= 0
	case *ir.UnaryExpr:
		return (n.Op() == ir.ONOT || n.Op() == ir.ONEG || n.Op() == ir.OBITNOT) && groupOperand(fn, n.X)
	case *ir.BinaryExpr:
		switch n.Op() {
		case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE,
			ir.OADD, ir.OSUB, ir.OMUL, ir.OAND, ir.OANDNOT, ir.OOR, ir.OXOR:
			return n.RType == nil && groupOperand(fn, n.X) && groupOperand(fn, n.Y)
		}
	}
	return false
}

func (w *workerPlan) groupMask(pos src.XPos, caller *ir.Func, site *workerSite, index ir.Node, guards ir.Nodes, init *ir.Nodes) *ir.Name {
	mask := typecheck.TempAt(pos, caller, types.Types[types.TINT])
	fixed := int64(0)
	for i, guard := range guards {
		if guard == nil {
			fixed |= 1 << i
		}
	}
	init.Append(typecheck.Stmt(ir.NewAssignStmt(pos, mask, ir.NewInt(pos, fixed))))
	// Never evaluate a go argument twice. Even the range key may have
	// changed as a side effect of preparing the record.
	var capture func(ir.Node) ir.Node
	capture = func(n ir.Node) ir.Node {
		switch n := n.(type) {
		case *ir.Name:
			return w.argument(pos, site.field+groupField(site.target.Func, n), index)
		case *ir.BasicLit:
			return n
		}
		v := ir.Copy(n)
		v.SetPos(pos)
		ir.EditChildren(v, capture)
		return v
	}
	for i, guard := range guards {
		if guard != nil {
			bits := ir.NewBinaryExpr(pos, ir.OOR, mask, ir.NewInt(pos, 1<<i))
			set := ir.NewAssignStmt(pos, mask, bits)
			init.Append(typecheck.Stmt(ir.NewIfStmt(pos, capture(guard), ir.Nodes{set}, nil)))
		}
	}
	return mask
}
