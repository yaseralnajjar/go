// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Identify one sender with close rights before lowering the launches.
// Either main owns the send end and all workers are receive-only, or a
// single worker closes as its final statement and main never sends.
// finishChannels rejects aliases and operations through them.
type channelProtocol struct {
	close    *ir.UnaryExpr
	receiver *ir.Func
}

func planChannel(funcs []*ir.Func) channelProtocol {
	if base.Ctxt.Pkgpath == "main" {
		for _, fn := range funcs {
			if fn.Sym().Name == "main" && concreteBody(fn) {
				return mainProtocol(fn)
			}
		}
	}
	return channelProtocol{}
}

func sendsTo(n ir.Node, ch *ir.Name) bool {
	return ir.Any(n, func(n ir.Node) bool {
		send, ok := n.(*ir.SendStmt)
		return ok && send.Chan == ch
	})
}

func mainProtocol(main *ir.Func) channelProtocol {
	var sender *ir.GoDeferStmt
	var ch *ir.Name
	var end *ir.UnaryExpr
	// Only a direct launch can own the send end. A launch inside a
	// range can execute repeatedly, even with just one syntactic site.
	for _, stmt := range main.Body {
		bad := ir.Any(stmt, func(n ir.Node) bool {
			launch, ok := n.(*ir.GoDeferStmt)
			if !ok || launch.Op() != ir.OGO {
				return false
			}
			worker := directTarget(launch.Call)
			if !handoffWorker(worker) {
				return true
			}
			first := worker.Type().Param(0)
			x := workerChannel(launch.Call.(*ir.CallExpr))
			if x == nil || ch != nil && ch != x || !scalar(first.Type.Elem()) {
				return true
			}
			ch = x
			if first.Type.ChanDir() == types.Crecv {
				return false
			}
			if sender != nil || launch != stmt || !concreteBody(worker) {
				return true
			}
			sender = launch
			end, _ = worker.Body[len(worker.Body)-1].(*ir.UnaryExpr)
			return end == nil || end.Op() != ir.OCLOSE || end.X != first.Nname || len(end.Init()) != 0
		})
		if bad {
			return channelProtocol{}
		}
	}
	if ch == nil {
		return channelProtocol{}
	}
	for _, stmt := range main.Body {
		if end != nil && sendsTo(stmt, ch) {
			return channelProtocol{}
		}
		if close, ok := stmt.(*ir.UnaryExpr); ok && close.Op() == ir.OCLOSE && close.X == ch {
			if end != nil || len(close.Init()) != 0 {
				return channelProtocol{}
			}
			end = close
		}
	}
	if end == nil {
		return channelProtocol{}
	}
	return channelProtocol{close: end, receiver: main}
}

// A closed receive and a cancelled goroutine take different exits.
// Neither is allowed to write a range destination. A normal comma-ok
// receive commits both results together, even if their targets coincide.
func (c *checker) receivePair(at ir.Node) (ir.Nodes, ir.Node, *ir.Name) {
	pos := at.Pos()
	ch := typecheck.ConvNop(c.shared, types.Types[types.TUNSAFEPTR])
	call := typecheck.Call(pos, typecheck.LookupRuntime("ownershipReceive"), ir.Nodes{ch}, false)
	word := typecheck.TempAt(pos, c.fn, types.Types[types.TUINT64])
	ok := typecheck.TempAt(pos, c.fn, types.Types[types.TBOOL])
	body := c.checkedExchange(pos, word, call, ok)
	t := c.shared.Type().Elem()
	var value ir.Node = word
	if t.IsBoolean() {
		value = typecheck.Expr(ir.NewBinaryExpr(pos, ir.ONE, word, ir.NewInt(pos, 0)))
	}
	return body, typecheck.Conv(value, t), ok
}

func (c *checker) commaReceive(n *ir.AssignListStmt) ir.Node {
	for _, dst := range n.Lhs {
		x, ok := dst.(*ir.Name)
		if !ok || !ir.IsBlank(x) && !scalar(x.Type()) {
			reject(n, "shared receive requires named scalar destinations")
			return n
		}
		c.write(x)
	}
	body, value, ok := c.receivePair(n)
	var ready ir.Node = ok
	if !ir.IsBlank(n.Lhs[1]) {
		ready = typecheck.Conv(ok, n.Lhs[1].Type())
	}
	n.SetOp(ir.OAS2)
	n.Rhs = ir.Nodes{value, ready}
	n.SetTypecheck(0)
	n.SetInit(append(ir.TakeInit(n), body...))
	return typecheck.Stmt(n)
}

// Each continuation either takes a message or waits. This receiver
// cannot replenish the queue itself, so no iteration can spin locally.
func (c *checker) drain(n *ir.RangeStmt) ir.Node {
	if !scalar(c.shared.Type().Elem()) || n.Label != nil || n.Value != nil || sendsTo(n, c.shared) ||
		c.fn != c.protocol.receiver && c.shared.Type().ChanDir() != types.Crecv {
		reject(n, "unsupported range operand for shared channel")
		return n
	}
	pos := n.Pos()
	body, value, ok := c.receivePair(n)
	done := ir.NewUnaryExpr(pos, ir.ONOT, ok)
	body.Append(ir.NewIfStmt(pos, done, ir.Nodes{ir.NewBranchStmt(pos, ir.OBREAK, nil)}, nil))
	if n.Key != nil && !ir.IsBlank(n.Key) {
		x, named := n.Key.(*ir.Name)
		if !named || x.Addrtaken() || x.IsClosureVar() || !types.Identical(x.Type(), value.Type()) {
			reject(n, "channel range requires a scalar name with no retained address")
			return n
		}
		c.write(x)
		as := ir.NewAssignStmt(pos, x, value)
		if n.Def {
			as.Def = true
			x.Defn = as
		}
		body.Append(as)
	}
	c.loop(n, nil, nil)
	loop := ir.NewForStmt(pos, nil, nil, nil, append(body, n.Body...), false)
	loop.SetInit(ir.TakeInit(n))
	pkg := typecheck.Target
	if pkg.OwnershipDrains == nil {
		pkg.OwnershipDrains = make(map[*ir.ForStmt]bool)
	}
	pkg.OwnershipDrains[loop] = true
	return typecheck.Stmt(loop)
}
