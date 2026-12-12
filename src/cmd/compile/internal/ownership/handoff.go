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

// The worker takes the shared channel followed by scalar snapshots.
// Channel results, indirect calls and pointer captures have no transfer
// contract in this mode.
func handoffWorker(fn *ir.Func) bool {
	if fn == nil || fn.OClosure != nil || fn.Type().Recv() != nil || fn.Type().HasShape() ||
		fn.Type().IsVariadic() || fn.Type().NumResults() != 0 || fn.Type().NumParams() == 0 {
		return false
	}
	params := fn.Type().Params()
	if t := params[0].Type; !t.IsChan() || !scalar(t.Elem()) {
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
	if n != c.spawnSite || c.shared == nil || !ok || call.Op() != ir.OCALLFUNC {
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
		cancelled := typecheck.TempAt(pos, c.fn, types.Types[types.TBOOL])
		call := typecheck.Call(pos, typecheck.LookupRuntime("ownershipWorkerExchange"), args, false)
		stmts = append(stmts, typecheck.Stmt(ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{word, cancelled}, ir.Nodes{call})))
		cleanup := append(c.cleanup(pos, 0, nil), ir.NewReturnStmt(pos, nil))
		stmts = append(stmts, typecheck.Stmt(ir.NewIfStmt(pos, cancelled, cleanup, nil)))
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

func (c *checker) receiveShared(n ir.Node, recv *ir.UnaryExpr, dst ir.Nodes) ir.Node {
	if len(recv.Init()) != 0 || len(dst) > 1 {
		reject(n, "shared channel requires a single-value receive")
		return n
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
