// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"internal/abi/ownershipabi"
	"slices"
)

// Fixed packets have already been rewritten to pointer channels. The
// remaining slice channels need a descriptor for each individual send.
func channelPayload(elem *types.Type) int64 {
	if elem.IsPtr() {
		return elem.Elem().Size()
	}
	if fixedSlice(elem) {
		return ownershipabi.SliceMessage + elem.Elem().Size()
	}
	return 0
}

func frameElement(t *types.Type) bool { return wordValue(t) || fixedSlice(t) }

// A two-index prefix keeps the allocation base and full capacity.
// Sending it consumes the original owner, including the unused tail.
func sliceSendOwner(value ir.Node) *ir.Name {
	if v, ok := value.(*ir.SliceExpr); ok {
		if !slicePrefix(v) {
			return nil
		}
		value = v.X
	}
	p, _ := value.(*ir.Name)
	return p
}

// The exchange consumes the backing record before parking. The record
// remains in the cleanup order, empty after a successful transfer.
func (c *checker) sendSlice(n *ir.SendStmt, direct bool) ir.Node {
	p, ok := n.Value.(*ir.Name)
	if !direct || !ok || len(n.Init()) != 0 || !types.Identical(p.Type(), n.Chan.Type().Elem()) ||
		!c.resultSlices.Has(p) || c.frame[p] == nil || c.live[p] <= 0 || c.growing[p] == nil ||
		c.retainedSlices[p] || p.Addrtaken() || p.IsClosureVar() || !slices.Contains(c.heap, p) {
		reject(n, "slice send requires an exclusive local allocation")
		return n
	}
	for _, loop := range c.loops {
		if loop.rangeRoot == p {
			reject(n, "cannot send a slice borrowed by range")
			return n
		}
	}
	if _, _, ok := c.move(n, p); !ok {
		return n
	}
	pos := n.Pos()
	call := c.sliceSendCall(n, p, "ownershipSendSlice")
	recordSliceStorage(call, c.growing[p])
	drops := append(c.cleanup(pos, frameExit(nil)), ir.NewReturnStmt(pos, nil))
	return typecheck.Stmt(ir.NewIfStmt(pos, call, drops, nil))
}

func (c *checker) sliceSendCall(n *ir.SendStmt, p *ir.Name, name string) *ir.CallExpr {
	elem := p.Type().Elem()
	storage := c.growing[p]
	pos := n.Pos()
	channel := typecheck.ConvNop(n.Chan, types.Types[types.TUNSAFEPTR])
	fn := typecheck.LookupRuntime(name, elem, storage.Type())
	return typecheck.Call(pos, fn, ir.Nodes{channel, p, typecheck.NodAddr(storage), ir.NewUintptr(pos, elem.Size())}, false).(*ir.CallExpr)
}

// Install the record and the cancellation result in the same operation.
// A successful nil message and an interrupted wait both yield nil headers.
func (c *checker) receiveSlice(n ir.Node, recv *ir.UnaryExpr, direct bool) ir.Node {
	as, ok := n.(*ir.AssignStmt)
	if !ok || !direct || !as.Def || len(recv.Init()) != 0 || as.Y != recv {
		reject(n, "slice receive requires a direct declaration")
		return n
	}
	p, ok := as.X.(*ir.Name)
	if !ok || ir.IsBlank(p) || p.Defn != as || p.Addrtaken() || p.IsClosureVar() || c.live[p] != 0 || c.frame[p] != as || !types.Identical(p.Type(), recv.Type()) {
		reject(n, "slice receive requires a fresh local owner")
		return n
	}
	pos := n.Pos()
	elem := p.Type().Elem()
	storage := c.sliceRecord(p)
	stop := typecheck.TempAt(pos, c.fn, types.Types[types.TBOOL])
	received := c.receives[recv]
	if received == nil {
		received = typecheck.TempAt(pos, c.fn, types.Types[types.TBOOL])
	}
	channel := typecheck.ConvNop(recv.X, types.Types[types.TUNSAFEPTR])
	fn := typecheck.LookupRuntime("ownershipReceiveSlice", storage.Type(), elem)
	call := typecheck.Call(pos, fn, ir.Nodes{channel, typecheck.NodAddr(storage), ir.NewUintptr(pos, elem.Size()), typecheck.NodAddr(stop), typecheck.NodAddr(received)}, false).(*ir.CallExpr)
	as.Y = call
	as.PtrInit().Append(typecheck.Stmt(ir.NewAssignStmt(pos, storage, nil)))
	recordSliceStorage(call, storage)
	recordFrameCall(c.fn, p, call, nil)
	c.declare(p)
	c.trackSlice(p, 0)
	c.setExtent(p, extent{})
	return as
}

func receiveStop(rhs ir.Node) *ir.Name {
	if borrowRuntimeCall(rhs) != "ownershipReceiveSlice" {
		return nil
	}
	call := rhs.(*ir.CallExpr)
	if len(call.Args) != 5 {
		return nil
	}
	return receiveFlag(call.Args[3])
}

func receiveFlag(arg ir.Node) *ir.Name {
	addr, ok := arg.(*ir.AddrExpr)
	if !ok || addr.Op() != ir.OADDR || len(addr.Init()) != 0 {
		return nil
	}
	stop, _ := addr.X.(*ir.Name)
	return stop
}

// Match a transfer with its own storage, exact width and channel
// direction. Neither a view nor an address of a different record can
// supply the base. Track the exact statement that consumes the owner.
// verifyViews checks all paths from it, including loop backedges.
func (a *fixedAudit) sliceMessage(call *ir.CallExpr, parent ir.Node, send bool) bool {
	offer := borrowRuntimeCall(call) == "ownershipOfferSlice"
	name, nargs := "ownershipReceiveSlice", 5
	if offer {
		name, nargs = "ownershipOfferSlice", 4
	} else if send {
		name, nargs = "ownershipSendSlice", 4
	}
	if !frameScheduler(a.viewCaller) || !plainRuntimeCall(call, name, nargs) {
		return false
	}
	ch := frameChannel(a.viewCaller, call.Args[0])
	if ch == nil || !fixedSlice(ch.Type().Elem()) {
		return false
	}
	t := ch.Type().Elem()
	var p *ir.Name
	addr, width := call.Args[1], call.Args[2]
	if offer {
		reg, ok := parent.(*ir.CallExpr)
		p, _ = call.Args[1].(*ir.Name)
		if !ok || !plainRuntimeCall(reg, "ownershipRegister", 5) || reg.Args[4] != call ||
			!selectAddress(reg.Args[0], ch) || !ch.Type().ChanDir().CanSend() || !a.defined[p] || a.owners[p].def == nil {
			return false
		}
		addr, width = call.Args[2], call.Args[3]
	} else if send {
		guard, ok := parent.(*ir.IfStmt)
		p, _ = call.Args[1].(*ir.Name)
		if !ok || guard.Cond != call || !frameShutdown(guard) || !ch.Type().ChanDir().CanSend() ||
			!a.defined[p] || a.stackGrowth.Has(p) || a.owners[p].def == nil ||
			a.statements[guard] == nil || a.statements[a.owners[p].def] == nil || a.transfers[guard] != nil {
			return false
		}
		addr, width = call.Args[2], call.Args[3]
	} else {
		as, ok := parent.(*ir.AssignStmt)
		if !ok || as.Y != call || !ch.Type().ChanDir().CanRecv() {
			return false
		}
		p, _ = as.X.(*ir.Name)
		if p == nil || a.owners[p].def != as || a.defined[p] {
			return false
		}
	}
	ref, ok := addr.(*ir.AddrExpr)
	if !ok || ref.Op() != ir.OADDR || len(ref.Init()) != 0 || a.storage[p] == nil || ref.X != a.storage[p] ||
		a.storage[p].Esc() == ir.EscHeap || !types.Identical(t, p.Type()) || len(width.Init()) != 0 || !width.Type().IsUintptr() || !integerLiteral(width, t.Elem().Size()) {
		return false
	}
	if send {
		// The cleanup slot stays in lexical scope. Only the path
		// executing this particular send loses the payload.
		if a.transfers == nil {
			a.transfers = make(map[ir.Node]*ir.Name)
		}
		a.transfers[parent] = p
	}
	return true
}

func receivedSliceGuard(fn *ir.Func, call, next ir.Node) bool {
	stop := receiveStop(call)
	if stop == nil {
		return false
	}
	received := receiveFlag(call.(*ir.CallExpr).Args[4])
	valid := func(flag *ir.Name) bool {
		return flag != nil && flag.AutoTemp() && flag.Class == ir.PAUTO && flag.Curfn == fn &&
			flag.Type() == types.Types[types.TBOOL] && flag.Esc() != ir.EscHeap
	}
	guard, ok := next.(*ir.IfStmt)
	return ok && received != stop && valid(stop) && valid(received) && guard.Cond == stop && frameShutdown(guard)
}
