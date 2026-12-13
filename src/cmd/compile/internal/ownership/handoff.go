// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

func handoffElement(t *types.Type) bool {
	return scalar(t) || pointer(t) && t.Elem().Size() > 0
}

// The named slot supplies the payload and takes it back if shutdown cancels
// the transfer. Only an owner in the sending frame can serve as that slot.
func sentOwner(fn *ir.Func, send *ir.SendStmt) *ir.Name {
	p, ok := send.Value.(*ir.Name)
	elem := send.Chan.Type().Elem()
	if !ok || !pointer(elem) || elem.Elem().Size() == 0 || !types.Identical(p.Type(), elem) ||
		p.Class != ir.PAUTO || p.Curfn != fn || p.IsClosureVar() {
		return nil
	}
	return p
}

// The worker takes the shared channel followed by scalar snapshots.
// Channel results, indirect calls and pointer captures have no transfer
// contract in this mode.
func handoffWorker(fn *ir.Func) bool {
	if fn == nil || fn.OClosure != nil || fn.Type().Recv() != nil || fn.Type().HasShape() ||
		fn.Type().IsVariadic() || fn.Type().NumResults() != 0 || fn.Type().NumParams() == 0 {
		return false
	}
	params := fn.Type().Params()
	if t := params[0].Type; !t.IsChan() || !handoffElement(t.Elem()) {
		return false
	}
	for _, f := range params[1:] {
		if !scalar(f.Type) {
			return false
		}
	}
	return true
}

func (c *checker) initHandoff() {
	if handoffWorker(c.fn) {
		c.shared, _ = c.fn.Type().Param(0).Nname.(*ir.Name)
	}
	if base.Ctxt.Pkgpath != "main" || c.fn.Sym().Name != "main" {
		return
	}
	for _, n := range c.fn.Body {
		if s, ok := n.(*ir.GoDeferStmt); ok && s.Op() == ir.OGO {
			if c.spawnSite != nil {
				reject(s, "only one direct worker spawn is supported")
				return
			}
			c.spawnSite = s
		}
	}
}

func sharedChan(pos src.XPos, typ *types.Type) ir.Node {
	ch := typecheck.Call(pos, typecheck.LookupRuntime("ownershipSharedChan"), nil, false)
	return typecheck.ConvNop(ch, typ)
}

func (c *checker) spawn(n *ir.GoDeferStmt) ir.Node {
	call, ok := n.Call.(*ir.CallExpr)
	if n != c.spawnSite || !ok || call.Op() != ir.OCALLFUNC {
		reject(n, "goroutines are unsupported outside a direct shared-channel worker call in main")
		return n
	}
	target, ok := call.Fun.(*ir.Name)
	if !ok || target.Class != ir.PFUNC || !handoffWorker(target.Func) ||
		(!c.functions[target.Func] && !target.Sym().Pkg.Direct) || len(call.Args) != target.Type().NumParams() || len(call.Init()) != 0 {
		reject(n, "goroutines are unsupported for this worker signature")
		return n
	}
	first := call.Args[0]
	if conv, ok := first.(*ir.ConvExpr); ok && conv.Op() == ir.OCONVNOP && len(conv.Init()) == 0 {
		first = conv.X
	}
	if c.shared == nil {
		reject(n, "worker requires an unbuffered shared channel")
		return n
	}
	if first != c.shared {
		reject(n, "worker requires the channel made by main")
		return n
	}
	pos := n.Pos()
	fields := make([]*types.Field, 0, len(call.Args)-1)
	for i, arg := range call.Args[1:] {
		c.value(arg)
		fields = append(fields, types.NewField(pos, typecheck.LookupNum("arg", i), arg.Type()))
	}
	init := ir.TakeInit(n)
	args := ir.Nodes{sharedChan(pos, target.Type().Param(0).Type)}
	if len(fields) != 0 {
		rec := ir.NewNameAt(pos, typecheck.Lookup("ownership.args"), types.NewStruct(fields))
		rec.Class = ir.PEXTERN
		typecheck.Target.Externs = append(typecheck.Target.Externs, rec)
		var dst ir.Nodes
		for i := range fields {
			dst = append(dst, typecheck.DotField(pos, rec, i))
			args = append(args, typecheck.DotField(pos, rec, i))
		}
		init = append(init, typecheck.Stmt(ir.NewAssignListStmt(pos, ir.OAS2, dst, call.Args[1:])))
	}
	adapter := ir.NewFunc(pos, pos, typecheck.Lookup("ownership.worker"), types.NewSignature(nil, nil, nil))
	adapter.Pragma = ir.Nosplit | ir.Noinline
	typecheck.DeclFunc(adapter)
	invoke := typecheck.Call(pos, target, args, false).(*ir.CallExpr)
	invoke.NoInline = true // the linker verifies this exact edge
	adapter.Body = ir.Nodes{invoke}
	typecheck.FinishFuncBody()
	init = append(init, typecheck.Call(pos, typecheck.LookupRuntime("ownershipSpawn"), nil, false))
	return typecheck.Stmt(ir.NewBlockStmt(pos, init))
}

func (c *checker) exchange(n ir.Node, value ir.Node, dst *ir.AssignStmt) ir.Node {
	pos := n.Pos()
	send := value != nil
	if !send {
		value = ir.NewInt(pos, 0)
	} else if value.Type().IsBoolean() {
		conv := ir.NewConvExpr(pos, ir.OCONV, types.Types[types.TUINT8], value)
		conv.SetTypecheck(1)
		value = conv
	}
	args := ir.Nodes{typecheck.ConvNop(c.shared, types.Types[types.TUNSAFEPTR]), typecheck.Conv(value, types.Types[types.TUINT64]), ir.NewBool(pos, send)}
	stmts := ir.TakeInit(n)
	var result ir.Node
	if c.shared.Class == ir.PPARAM {
		// A suspended worker may be resumed solely to release its owners.
		// This branch precedes the receive assignment and all user code.
		word := ir.BlankNode
		if dst != nil {
			word = typecheck.TempAt(pos, c.fn, types.Types[types.TUINT64])
		}
		call := typecheck.Call(pos, typecheck.LookupRuntime("ownershipWorkerExchange"), args, false)
		stmts = append(stmts, c.workerExchange(pos, word, call)...)
		result = word
	} else {
		result = typecheck.Call(pos, typecheck.LookupRuntime("ownershipExchange"), args, false)
		if dst == nil {
			stmts = append(stmts, result)
		}
	}
	if dst != nil {
		typ := dst.Y.Type()
		if typ.IsBoolean() {
			result = typecheck.Expr(ir.NewBinaryExpr(pos, ir.ONE, result, ir.NewInt(pos, 0)))
		}
		dst.Y = typecheck.Conv(result, typ)
		dst.SetTypecheck(0)
		stmts = append(stmts, typecheck.Stmt(dst))
	}
	return typecheck.Stmt(ir.NewBlockStmt(pos, stmts))
}

// The runtime can resume a worker solely to drop its owners. Establish
// the result slot's final ownership before taking the cancellation exit.
func (c *checker) workerExchange(pos src.XPos, dst, call ir.Node) ir.Nodes {
	cancelled := typecheck.TempAt(pos, c.fn, types.Types[types.TBOOL])
	assign := ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{dst, cancelled}, ir.Nodes{call})
	drops := append(c.cleanup(pos, 0, nil), ir.NewReturnStmt(pos, nil))
	return ir.Nodes{typecheck.Stmt(assign), typecheck.Stmt(ir.NewIfStmt(pos, cancelled, drops, nil))}
}

// exchangePointer writes back exactly what the frame still owns. A
// completed send leaves nil. On cancellation the mailbox can return an
// undelivered send or a delivery that the worker never consumed.
func (c *checker) exchangePointer(n ir.Node, p *ir.Name, sending bool) ir.Node {
	pos := n.Pos()
	c.guardDrop(p)
	if !sending {
		c.newCaptureDrop(p)
	}
	slot := c.dropSlot(p)
	var value ir.Node = ir.NewNilExpr(pos, p.Type())
	if sending {
		value = p
	}
	args := ir.Nodes{typecheck.ConvNop(c.shared, types.Types[types.TUNSAFEPTR]), value, ir.NewBool(pos, sending)}
	init := ir.TakeInit(n)
	elem := p.Type().Elem()
	if c.shared.Class == ir.PPARAM {
		call := typecheck.Call(pos, typecheck.LookupRuntime("ownershipWorkerExchangePointer", elem, elem), args, false)
		init = append(init, c.workerExchange(pos, slot, call)...)
	} else {
		call := typecheck.Call(pos, typecheck.LookupRuntime("ownershipExchangePointer", elem, elem), args, false)
		init = append(init, typecheck.Stmt(ir.NewAssignStmt(pos, slot, call)))
	}
	if !sending && slot != p {
		// Preserve the original declaration as the unique definition of p.
		as := n.(*ir.AssignStmt)
		as.Y = slot
		init = append(init, as)
	}
	return typecheck.Stmt(ir.NewBlockStmt(pos, init))
}

func (c *checker) receiveShared(n ir.Node, recv *ir.UnaryExpr, dst ir.Nodes, direct bool) ir.Node {
	if len(recv.Init()) != 0 || len(dst) > 1 {
		reject(n, "shared channel requires a single-value receive")
		return n
	}
	if recv.Type().IsPtr() {
		if !direct || len(dst) != 1 {
			reject(n, "pointer receive requires a fresh local owner")
			return n
		}
		p, ok := dst[0].(*ir.Name)
		if !ok || ir.IsBlank(p) || p.Class != ir.PAUTO || p.Curfn != c.fn || p.IsClosureVar() || p.Defn != n || !types.Identical(p.Type(), recv.Type()) || c.live[p] != 0 {
			reject(n, "pointer receive requires a fresh local owner")
			return n
		}
		c.declare(p)
		c.heap = append(c.heap, p)
		return c.exchangePointer(n, p, false)
	}
	if len(dst) == 0 {
		return c.exchange(n, nil, nil)
	}
	p, ok := dst[0].(*ir.Name)
	if !ok || !ir.IsBlank(p) && !scalar(p.Type()) {
		reject(n, "shared receive requires a named scalar")
		return n
	}
	c.write(p)
	return c.exchange(n, nil, n.(*ir.AssignStmt))
}
