// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"go/constant"
	"internal/abi/ownershipabi"
	"slices"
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
	first := base % ownershipabi.ChildOffset
	test, ok := n.(*ir.BinaryExpr)
	if !ok || len(test.Init()) != 0 || id == nil || id.Type() != types.Types[types.TINT] ||
		base > ownershipabi.MaxWorkerEntry || first < 1 || count < 1 || count > ownershipabi.MaxWorkerID || first-1 > ownershipabi.MaxWorkerID-count || len(test.Y.Init()) != 0 {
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
		if len(body) < len(w.sites)+2 || borrowRuntimeCall(body[len(body)-1]) != "ownershipFatal" {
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
	for _, site := range w.sites {
		if site.base != base || base > ownershipabi.MaxWorkerID || site.field != field || (site.count > 1) != (site.index != nil) ||
			len(body) == 0 {
			return false
		}
		if site.group {
			parent := w.children[site.target.Func]
			if id == nil || site.batch != nil || site.dictionary != nil || !parent.group || len(parent.sites) < 2 || parent.count != int64(len(parent.sites)) || len(body) < len(parent.sites) {
				return false
			}
			// Verify each original source edge independently, including
			// duplicate targets. The parent itself must have no arm.
			for i, edge := range parent.sites {
				arm := site
				arm.target = edge.target
				arm.base += int64(i) * ownershipabi.ChildOffset
				if arm.target == nil || arm.target.Func == nil || !types.Identical(site.target.Type(), arm.target.Type()) ||
					len(w.children[arm.target.Func].sites) != 0 || !w.validArm(body[i], &arm, id) {
					return false
				}
			}
			body = body[len(parent.sites):]
		} else {
			if !w.validArm(body[0], &site, id) {
				return false
			}
			body = body[1:]
			if len(w.children[site.target.Func].sites) != 0 {
				if id == nil || site.batch != nil || site.dictionary != nil {
					return false
				}
				var ok bool
				body, ok = w.childArms(body, site, id)
				if !ok {
					return false
				}
			}
		}
		field += len(WorkerParams(site.target.Func)) - len(site.slots)
		base += site.count
	}
	return len(body) == 0 && (w.captures == nil || field == w.captures.Type().NumFields())
}

// Independently check the dispatch table against the launch bounds.
// Every edge consumes one worker and all its descendants. Multiple
// paths to an arm must agree on its target and capture interpretation.
func (w *workerPlan) childArms(body ir.Nodes, site workerSite, id *ir.Name) (ir.Nodes, bool) {
	queue := []*ir.Func{site.target.Func}
	targets := make(map[int64]*ir.Name)
	tags := make(map[*ir.Func]int64)
	for len(queue) != 0 {
		parent := w.children[queue[0]]
		queue = queue[1:]
		left := parent.count
		if left < 0 || left >= ownershipabi.MaxWorkerID {
			return nil, false
		}
		for _, edge := range parent.sites {
			if edge.tag < 1 || edge.tag >= ownershipabi.MaxWorkerID || edge.target == nil || edge.target.Func == nil ||
				!types.Identical(site.target.Type(), edge.target.Type()) {
				return nil, false
			}
			n := w.children[edge.target.Func].count
			if n < 0 || n >= left {
				return nil, false
			}
			left -= 1 + n
			if first := targets[edge.tag]; first != nil {
				if first != edge.target {
					return nil, false
				}
				continue
			}
			if tags[edge.target.Func] != 0 || len(body) == 0 {
				return nil, false
			}
			targets[edge.tag] = edge.target
			tags[edge.target.Func] = edge.tag
			other := site
			other.base += edge.tag * ownershipabi.ChildOffset
			other.target = edge.target
			if !w.validArm(body[0], &other, id) {
				return nil, false
			}
			body = body[1:]
			queue = append(queue, edge.target.Func)
		}
		if left != 0 {
			return nil, false
		}
	}
	return body, true
}

func (w *workerPlan) validArm(n ir.Node, site *workerSite, id *ir.Name) bool {
	if id != nil {
		arm, ok := n.(*ir.IfStmt)
		if !ok || len(arm.Init()) != 0 || len(arm.Else) != 0 || len(arm.Body) != 2 || arm.Body[1].Op() != ir.ORETURN ||
			!workerInterval(arm.Cond, id, site.base, site.count) {
			return false
		}
		n = arm.Body[0]
	}
	call, ok := n.(*ir.CallExpr)
	return ok && call.Op() == ir.OCALLFUNC && call.Fun == site.target && !call.GoDefer && len(call.Init()) == 0 &&
		w.validWorkerArgs(call.Args, site, id)
}

// Every main-side construction must agree on the size of the same
// dense table. Worker lookups carry only the slot and cannot initialize
// a new channel or choose the payload size.
func sharedHandle(arg ir.Node, slot, count int) *ir.CallExpr {
	conv, ok := arg.(*ir.ConvExpr)
	if !ok || conv.Op() != ir.OCONVNOP || len(conv.Init()) != 0 || borrowRuntimeCall(conv.X) != "ownershipSharedChan" {
		return nil
	}
	handle := conv.X.(*ir.CallExpr)
	if len(handle.Args) != 4 || len(handle.Init()) != 0 || handle.GoDefer || slot < 0 || slot >= ownershipabi.MaxChannels {
		return nil
	}
	for i, want := range [...]int{slot, count} {
		if len(handle.Args[i].Init()) != 0 || bound(handle.Args[i], -1) != int64(want) {
			return nil
		}
	}
	return handle
}

func (w *workerPlan) validChannels() bool {
	count := len(w.channels)
	if count > ownershipabi.MaxChannels {
		return false
	}
	seen := make([]bool, count)
	for ch, i := range w.channels {
		as, ok := ch.Defn.(*ir.AssignStmt)
		if !ok || as.X != ch || !ch.Type().IsChan() || i < 0 || i >= count || seen[i] {
			return false
		}
		call := sharedHandle(as.Y, i, count)
		if call == nil || !types.Identical(as.Y.Type(), ch.Type()) {
			return false
		}
		var size int64
		if elem := ch.Type().Elem(); elem.IsPtr() {
			size = elem.Elem().Size()
		}
		capacity, width := call.Args[2], call.Args[3]
		if len(capacity.Init()) != 0 || !capacity.Type().IsUintptr() || len(width.Init()) != 0 || bound(width, -1) != size {
			return false
		}
		seen[i] = true
	}
	for i := range w.sites {
		site := &w.sites[i]
		if site.batch != nil && !site.batch.validSplit(w, site) {
			return false
		}
		for _, slot := range site.slots {
			if slot < 0 || slot >= count {
				return false
			}
		}
	}
	return true
}

func workerHandle(arg ir.Node, slot int) bool {
	handle := sharedHandle(arg, slot, 0)
	if handle == nil {
		return false
	}
	for _, v := range handle.Args[2:] {
		if len(v.Init()) != 0 || bound(v, -1) != 0 {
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
	params := WorkerParams(site.target.Func)
	if len(args) != len(params) || len(args) < len(site.slots) {
		return false
	}
	channels := 0
	for i, arg := range args {
		if params[i].Type.IsChan() {
			if channels >= len(site.slots) || !workerHandle(arg, site.slots[channels]) {
				return false
			}
			channels++
			continue
		}
		field := site.field + i - channels
		if site.count > 1 {
			sub, ok := arg.(*ir.IndexExpr)
			if !ok || !sub.Bounded() || len(sub.Init()) != 0 || !workerOffset(sub.Index, id, site.base) ||
				!sub.X.Type().IsArray() || sub.X.Type().NumElem() != site.count {
				return false
			}
			arg = sub.X
		}
		if !w.captureField(arg, field) {
			return false
		}
	}
	return channels == len(site.slots)
}

func (w *workerPlan) captureField(arg ir.Node, field int) bool {
	sel, ok := arg.(*ir.SelectorExpr)
	return ok && sel.Op() == ir.ODOT && len(sel.Init()) == 0 && sel.X == w.captures &&
		w.captures != nil && field >= 0 && field < w.captures.Type().NumFields() && sel.Selection == w.captures.Type().Field(field)
}

// Validate the write half of the adapter contract. The argument stores
// must use the same slot that dispatch adds to the base of this site.
func (w *workerPlan) validBatchLaunch(body ir.Nodes, site *workerSite, slot *ir.Name) bool {
	source, ok := site.stmt.Call.(*ir.CallExpr)
	if !ok || len(body) == 0 || len(site.slots) != 1 || len(source.Args) == 0 || site.dictionary != nil {
		return false
	}
	args := source.Args[1:]
	if len(args) > 0 {
		as, ok := body[0].(*ir.AssignListStmt)
		if !ok || as.Op() != ir.OAS2 || len(as.Init()) != 0 || len(as.Lhs) != len(args) || len(as.Rhs) != len(args) {
			return false
		}
		for i, dst := range as.Lhs {
			sub, ok := dst.(*ir.IndexExpr)
			if !ok || !sub.Bounded() || len(sub.Init()) != 0 || sub.Index != slot || as.Rhs[i] != args[i] ||
				!w.captureField(sub.X, site.field+i) || !sub.X.Type().IsArray() || sub.X.Type().NumElem() != site.count {
				return false
			}
		}
		body = body[1:]
	}
	if len(body) != 1 || borrowRuntimeCall(body[0]) != "ownershipSpawn" {
		return false
	}
	spawn := body[0].(*ir.CallExpr)
	if len(spawn.Init()) != 0 || len(spawn.Args) != 2 || len(spawn.Args[0].Init()) != 0 || spawn.Args[0].Op() != ir.OLITERAL {
		return false
	}
	add, ok := spawn.Args[1].(*ir.BinaryExpr)
	return ok && add.Op() == ir.OADD && len(add.Init()) == 0 && add.Y == slot && bound(add.X, -1) == site.base && len(add.X.Init()) == 0
}

// Match every guard against its source arm. Also count runtime calls
// independently, including hidden operands and guard cleanup, so a call
// outside the allowed statement lists cannot evade the check.
func validChildGuards(body ir.Nodes, plan childLaunch) bool {
	next := 0
	valid := true
	arms := childIntervals(body, func(n ir.Node) bool {
		branch, ok := n.(*ir.IfStmt)
		if !ok || borrowRuntimeCall(branch.Cond) != "ownershipSpawnChild" {
			return false
		}
		if next >= len(plan.sites) || !validChildGuard(branch, plan.sites[next].tag, int64(next)+1) {
			valid = false
		}
		next++
		return true
	})
	if !valid || next != len(plan.sites) || !slices.Equal(arms, plan.arms) {
		return false
	}
	var count func(ir.Node) bool
	count = func(n ir.Node) bool {
		if borrowRuntimeCall(n) == "ownershipSpawnChild" {
			next--
			if next < 0 {
				return true
			}
		}
		return ir.DoChildrenWithHidden(n, count)
	}
	return !slices.ContainsFunc(body, count) && next == 0
}

func validChildGuard(branch *ir.IfStmt, tag, ordinal int64) bool {
	if len(branch.Init()) != 0 || len(branch.Else) != 0 || len(branch.Body) == 0 {
		return false
	}
	ret, ok := branch.Body[len(branch.Body)-1].(*ir.ReturnStmt)
	if !ok || len(ret.Results) != 0 || len(ret.Init()) != 0 {
		return false
	}
	call, ok := branch.Cond.(*ir.CallExpr)
	if !ok || len(call.Init()) != 0 || call.GoDefer || call.IsDDD || call.RType != nil || call.DeferAt != nil || len(call.KeepAlive) != 0 || len(call.Args) != 2 {
		return false
	}
	for i, want := range [...]int64{tag, ordinal} {
		arg := call.Args[i]
		if arg == nil || len(arg.Init()) != 0 || arg.Type() != types.Types[types.TINT] || bound(arg, -1) != want {
			return false
		}
	}
	return true
}

// Reconstruct the call list from the source edges, including repeated
// targets. Every launch must use the one saved index and no fresh input.
func validGroupSpawns(body ir.Nodes, base int64, index ir.Node, edges []childSite) bool {
	if len(edges) < 2 || len(body) != len(edges) || base < 1 || base > ownershipabi.MaxWorkerID {
		return false
	}
	for i, n := range body {
		if borrowRuntimeCall(n) != "ownershipSpawn" {
			return false
		}
		call := n.(*ir.CallExpr)
		if len(call.Init()) != 0 || call.GoDefer || call.IsDDD || call.RType != nil || call.DeferAt != nil || len(call.KeepAlive) != 0 || len(call.Args) != 2 {
			return false
		}
		compute, entry := call.Args[0], call.Args[1]
		if len(compute.Init()) != 0 || !ir.IsConst(compute, constant.Bool) || ir.BoolVal(compute) || len(entry.Init()) != 0 {
			return false
		}
		want := base + int64(i)*ownershipabi.ChildOffset
		if index != nil {
			add, ok := entry.(*ir.BinaryExpr)
			if !ok || add.Op() != ir.OADD || len(add.X.Init()) != 0 {
				return false
			}
			offset := add.Y
			if index.Type() != types.Types[types.TINT] {
				conv, ok := offset.(*ir.ConvExpr)
				if !ok || len(conv.Init()) != 0 || conv.Op() != ir.OCONV && conv.Op() != ir.OCONVNOP ||
					conv.Type() != types.Types[types.TINT] || !index.Type().IsInteger() {
					return false
				}
				offset = conv.X
			}
			if offset != index {
				return false
			}
			entry = add.X
		}
		if bound(entry, -1) != want {
			return false
		}
	}
	return true
}
