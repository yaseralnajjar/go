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
	"internal/abi/ownershipabi"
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

// The launch list is a prefix of the direct sites in main. An integer
// range with just one spawn contributes a consecutive interval of IDs.
// Disjoint scalar snapshots keep a worker independent of the caller's stack.
type workerPlan struct {
	channel  *ir.Name
	sites    []workerSite
	captures *ir.Name
	next     int
}

type workerSite struct {
	stmt   *ir.GoDeferStmt
	index  ir.Node // induction variable for a repeated site
	count  int64
	field  int // first argument field in the shared capture record
	target *ir.Name
}

// Only the checker-created interval test and the source integer range may
// index a capture array. Both establish an index in [0, count).
func (w *workerPlan) argument(pos src.XPos, field int, index ir.Node) ir.Node {
	v := typecheck.DotField(pos, w.captures, field)
	if index == nil {
		return v
	}
	elem := ir.NewIndexExpr(pos, v, index)
	elem.SetBounded(true)
	return typecheck.Expr(elem)
}

func workerChannel(call *ir.CallExpr) *ir.Name {
	if len(call.Args) == 0 {
		return nil
	}
	first := call.Args[0]
	if conv, ok := first.(*ir.ConvExpr); ok && conv.Op() == ir.OCONVNOP && len(conv.Init()) == 0 {
		first = conv.X
	}
	name, _ := first.(*ir.Name)
	return name
}

func (c *checker) initHandoff() {
	if handoffWorker(c.fn) {
		c.shared, _ = c.fn.Type().Param(0).Nname.(*ir.Name)
	}
	if base.Ctxt.Pkgpath != "main" || c.fn.Sym().Name != "main" {
		return
	}
	w := &c.workers
	var fields []*types.Field
	var total int64
	for _, n := range c.fn.Body {
		var loop *ir.RangeStmt
		if r, ok := n.(*ir.RangeStmt); ok && len(r.Body) == 1 {
			n, loop = r.Body[0], r
		}
		s, ok := n.(*ir.GoDeferStmt)
		if !ok || s.Op() != ir.OGO {
			continue
		}
		site := workerSite{stmt: s, count: 1, field: len(fields)}
		if loop != nil {
			site.count = bound(loop.X, -1)
			if site.count < 1 || !loop.X.Type().IsInteger() || len(loop.X.Init()) != 0 || loop.Label != nil || loop.Value != nil {
				reject(s, "worker range requires a positive constant integer bound")
				return
			}
			if loop.Key == nil || ir.IsBlank(loop.Key) {
				loop.Key = typecheck.TempAt(loop.Pos(), c.fn, loop.X.Type())
			} else if key, ok := loop.Key.(*ir.Name); !ok || !loop.Def || key.Defn != loop {
				reject(s, "worker range requires a fresh index")
				return
			}
			if site.count > 1 {
				site.index = loop.Key
			}
		}
		if site.count > ownershipabi.MaxWorkers-total {
			reject(s, "too many direct worker spawns")
			return
		}
		total += site.count
		w.sites = append(w.sites, site)
		call, ok := s.Call.(*ir.CallExpr)
		if !ok || len(call.Args) == 0 {
			continue
		}
		if w.channel == nil {
			w.channel = workerChannel(call)
		}
		for _, arg := range call.Args[1:] {
			if t := arg.Type(); t != nil && scalar(t) {
				if site.index != nil {
					t = types.NewArray(t, site.count)
				}
				fields = append(fields, types.NewField(s.Pos(), typecheck.LookupNum("arg", len(fields)), t))
			}
		}
	}
	if len(fields) != 0 {
		w.captures = ir.NewNameAt(c.fn.Pos(), typecheck.Lookup("ownership.args"), types.NewStruct(fields))
		w.captures.Class = ir.PEXTERN
		typecheck.Target.Externs = append(typecheck.Target.Externs, w.captures)
	}
}

func sharedChan(pos src.XPos, typ *types.Type, capacity, size int64) ir.Node {
	ch := typecheck.Call(pos, typecheck.LookupRuntime("ownershipSharedChan"), ir.Nodes{ir.NewUintptr(pos, capacity), ir.NewUintptr(pos, size)}, false)
	return typecheck.ConvNop(ch, typ)
}

func (c *checker) spawn(n *ir.GoDeferStmt) ir.Node {
	w := &c.workers
	call, ok := n.Call.(*ir.CallExpr)
	if w.next >= len(w.sites) || w.sites[w.next].stmt != n || !ok || call.Op() != ir.OCALLFUNC {
		reject(n, "goroutines are unsupported outside a direct shared-channel worker call in main")
		return n
	}
	target, ok := call.Fun.(*ir.Name)
	if !ok || target.Class != ir.PFUNC || !handoffWorker(target.Func) ||
		(!c.functions[target.Func] && !target.Sym().Pkg.Direct) || len(call.Args) != target.Type().NumParams() || len(call.Init()) != 0 {
		reject(n, "goroutines are unsupported for this worker signature")
		return n
	}
	if c.shared == nil || workerChannel(call) != c.shared {
		reject(n, "worker requires the channel made by main")
		return n
	}
	pos := n.Pos()
	init := ir.TakeInit(n)
	site := &w.sites[w.next]
	site.target = target
	w.next++
	// A scalar argument may change the induction variable through a
	// closure or a synchronous borrow. Save the proven in-range value
	// before evaluating any part of the launch.
	var index ir.Node
	if site.index != nil && len(call.Args) > 1 {
		index = typecheck.TempAt(pos, c.fn, site.index.Type())
		save := typecheck.Stmt(ir.NewAssignStmt(pos, index, site.index))
		init = append(ir.Nodes{save}, init...)
	}
	var dst ir.Nodes
	for i, arg := range call.Args[1:] {
		c.value(arg)
		dst = append(dst, w.argument(pos, site.field+i, index))
	}
	if len(dst) != 0 {
		init = append(init, typecheck.Stmt(ir.NewAssignListStmt(pos, ir.OAS2, dst, call.Args[1:])))
	}
	init = append(init, typecheck.Call(pos, typecheck.LookupRuntime("ownershipSpawn"), nil, false))
	return typecheck.Stmt(ir.NewBlockStmt(pos, init))
}

// Keep the finite set of possible worker entries visible to the linker.
// No function pointer, caller stack address or interface crosses a launch.
func (c *checker) finishWorkers() {
	w := &c.workers
	if len(w.sites) == 0 {
		return
	}
	if w.next != len(w.sites) {
		reject(c.fn, "incomplete worker launch plan")
		return
	}
	pos := w.sites[0].stmt.Pos()
	adapter := ir.NewFunc(pos, pos, typecheck.Lookup("ownership.worker"), types.NewSignature(nil, nil, nil))
	adapter.Pragma = ir.Nosplit | ir.Noinline
	typecheck.DeclFunc(adapter)
	defer typecheck.FinishFuncBody()
	var id *ir.Name
	if len(w.sites) > 1 || w.sites[0].count > 1 {
		id = typecheck.TempAt(pos, adapter, types.Types[types.TINT])
		load := typecheck.Call(pos, typecheck.LookupRuntime("ownershipWorkerID"), nil, false)
		adapter.Body.Append(typecheck.Stmt(ir.NewAssignStmt(pos, id, load)))
	}
	base := int64(1)
	for _, site := range w.sites {
		pos := site.stmt.Pos()
		var index ir.Node
		if site.index != nil {
			index = typecheck.Expr(ir.NewBinaryExpr(pos, ir.OSUB, id, ir.NewInt(pos, base)))
		}
		sig := site.target.Type()
		args := ir.Nodes{sharedChan(pos, sig.Param(0).Type, 0, 0)}
		for i := 1; i < sig.NumParams(); i++ {
			var idx ir.Node
			if index != nil {
				idx = ir.DeepCopy(src.NoXPos, index)
			}
			args = append(args, w.argument(pos, site.field+i-1, idx))
		}
		call := typecheck.Call(pos, site.target, args, false).(*ir.CallExpr)
		call.NoInline = true
		if id == nil {
			adapter.Body = ir.Nodes{call}
			return
		}
		var test ir.Node
		if index == nil {
			test = ir.NewBinaryExpr(pos, ir.OEQ, id, ir.NewInt(pos, base))
		} else {
			test = ir.NewBinaryExpr(pos, ir.OLT, typecheck.Conv(index, types.Types[types.TUINT]), ir.NewInt(pos, site.count))
		}
		adapter.Body.Append(typecheck.Stmt(ir.NewIfStmt(pos, test, ir.Nodes{call, ir.NewReturnStmt(pos, nil)}, nil)))
		base += site.count
	}
	adapter.Body.Append(typecheck.Call(pos, typecheck.LookupRuntime("ownershipFatal"), nil, false))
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
	var result ir.Node = ir.BlankNode
	if dst != nil {
		result = typecheck.TempAt(pos, c.fn, types.Types[types.TUINT64])
	}
	name := "ownershipExchange"
	if c.shared.Class == ir.PPARAM {
		name = "ownershipWorkerExchange"
	}
	call := typecheck.Call(pos, typecheck.LookupRuntime(name), args, false)
	stmts = append(stmts, c.checkedExchange(pos, result, call)...)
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

// The runtime can resume a goroutine solely to drop its owners. Establish
// the result slot's final ownership before taking the cancellation exit.
func (c *checker) checkedExchange(pos src.XPos, dst, call ir.Node, extra ...ir.Node) ir.Nodes {
	cancelled := typecheck.TempAt(pos, c.fn, types.Types[types.TBOOL])
	assign := ir.NewAssignListStmt(pos, ir.OAS2, append(ir.Nodes{dst, cancelled}, extra...), ir.Nodes{call})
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
	name := "ownershipExchangePointer"
	if c.shared.Class == ir.PPARAM {
		name = "ownershipWorkerExchangePointer"
	}
	call := typecheck.Call(pos, typecheck.LookupRuntime(name, elem, elem), args, false)
	init = append(init, c.checkedExchange(pos, slot, call)...)
	if !sending && slot != p {
		// Preserve the original declaration as the unique definition of p.
		as := n.(*ir.AssignStmt)
		as.Y = slot
		init = append(init, as)
	}
	return typecheck.Stmt(ir.NewBlockStmt(pos, init))
}

func (c *checker) receiveShared(n ir.Node, recv *ir.UnaryExpr, dst ir.Nodes, direct bool) ir.Node {
	if len(recv.Init()) == 0 && len(dst) == 2 && scalar(recv.Type()) {
		return c.commaReceive(n.(*ir.AssignListStmt))
	}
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
