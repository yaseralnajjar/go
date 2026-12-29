// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Only a direct receive can be separated from the destination store.
// A named private header and an effect-free index remain stable while
// the caller is parked. Select has different operand evaluation rules.
func receiveIndex(n ir.Node) *ir.IndexExpr {
	as, ok := n.(*ir.AssignStmt)
	if !ok || as.Def || len(as.Init()) != 0 || as.Y == nil || as.Y.Op() != ir.ORECV || len(as.Y.Init()) != 0 {
		return nil
	}
	return receiveDestination(as)
}

func receiveDestination(as *ir.AssignStmt) *ir.IndexExpr {
	idx, ok := as.X.(*ir.IndexExpr)
	if !ok || idx.Op() != ir.OINDEX || idx.RType != nil || len(idx.Init()) != 0 || !types.Identical(idx.Type(), as.Y.Type()) ||
		len(idx.Index.Init()) != 0 || idx.Index.Op() != ir.OLITERAL && idx.Index.Op() != ir.ONAME {
		return nil
	}
	dst, ok := idx.X.(*ir.Name)
	if !ok || dst.IsClosureVar() || dst.Class != ir.PAUTO && dst.Class != ir.PPARAM {
		return nil
	}
	if pointerSlice(dst.Type()) || scalar(idx.Type()) && (dst.Type().IsArray() || view(dst.Type())) {
		return idx
	}
	return nil
}

// The receive completes before the destination bounds check. Until
// the store commits, the message belongs to a separate drop slot. The
// exchange handles cancellation and the bounds guard handles unwinding.
func (c *checker) receiveStore(as *ir.AssignStmt, recv *ir.UnaryExpr) ir.Node {
	pos := as.Pos()
	idx := as.X.(*ir.IndexExpr)
	tmp := typecheck.TempAt(pos, c.fn, recv.Type())
	fetch := ir.NewAssignStmt(pos, tmp, recv)
	fetch.Def = true
	tmp.Defn = fetch
	typecheck.Stmt(fetch)
	body := ir.Nodes{c.receiveLocal(fetch, recv, ir.Nodes{tmp}, true)}
	c.proveIndex(idx)
	if !idx.Bounded() && c.frame == nil && c.handlesFault() {
		if pointer(tmp.Type()) {
			c.guardDrop(tmp)
		}
		body = append(body, ir.NewIfStmt(pos, invalidIndex(idx), c.unwind(idx, guardedPanic(expressionFaults{idx})), nil))
		idx.SetBounded(true)
	}
	as.Y = tmp
	var store ir.Node = as
	if pointerSlice(idx.X.Type()) {
		store = c.replacePointerElement(as, idx, true)
	} else {
		c.write(idx)
	}
	return typecheck.Stmt(ir.NewBlockStmt(pos, append(body, store)))
}

// Reconstruct the delivered slot and its cancellation guard without
// relying on the channel state used to lower the source. For a private
// queue the result instead comes directly from its owning temporary.
func checkedReceiveStore(f *forwardFlow, p *flowPoint, src *ir.Name) bool {
	previous := func() ir.Node {
		if len(p.pred) != 1 {
			return nil
		}
		p = p.pred[0]
		return f.stmt[p]
	}
	store := f.stmt[p].(*ir.CallExpr)
	node := previous()
	if guard, ok := node.(*ir.IfStmt); ok && guard.Cond.Op() == ir.OGE {
		if !validReceiveBounds(guard, store.Args[0], store.Args[1], src) {
			return false
		}
		node = previous()
	}
	if as, ok := node.(*ir.AssignStmt); ok {
		slot, ok := as.Y.(*ir.Name)
		// Type checking updates an automatic temporary's Defn on
		// every assignment, including the clear after the store.
		// Inspect the actual incoming assignment here.
		if !ok || !as.Def || as.X != src || len(as.Init()) != 0 || !slot.AutoTemp() || slot.Curfn != src.Curfn || !types.Identical(slot.Type(), src.Type()) {
			return false
		}
		send, ok := slot.Defn.(*ir.AssignStmt)
		return ok && send.Def && send.X == slot && send.Y != nil && types.Identical(send.Y.Type(), src.Type())
	}
	guard, ok := node.(*ir.IfStmt)
	if !ok || !exitsOnTrue(guard) || !singleGuardedDrop(guard.Body, src) {
		return false
	}
	as, ok := previous().(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OAS2FUNC || len(as.Init()) != 0 || len(as.Lhs) != 2 || as.Lhs[0] != src || as.Lhs[1] != guard.Cond ||
		len(as.Rhs) != 1 || !borrowExchange(as.Rhs[0], src) {
		return false
	}
	return ir.IsNil(as.Rhs[0].(*ir.CallExpr).Args[1])
}

func exitsOnTrue(g *ir.IfStmt) bool {
	return len(g.Init()) == 0 && len(g.Else) == 0 && len(g.Body) > 0 && g.Body[len(g.Body)-1].Op() == ir.ORETURN
}

// The check compares the original index and the current length at
// full unsigned width. The store converts the same index to int.
func validReceiveBounds(guard *ir.IfStmt, dst, index ir.Node, slot *ir.Name) bool {
	test, ok := guard.Cond.(*ir.BinaryExpr)
	if !ok || test.Op() != ir.OGE || len(test.Init()) != 0 || !exitsOnTrue(guard) ||
		test.X.Type() != types.Types[types.TUINT64] || test.Y.Type() != types.Types[types.TUINT64] ||
		!sameReceiveIndex(test.X, index) || !singleGuardedDrop(guard.Body, slot) {
		return false
	}
	length, ok := receiveOperand(test.Y).(*ir.UnaryExpr)
	return ok && length.Op() == ir.OLEN && length.X == dst && len(length.Init()) == 0
}

func receiveOperand(n ir.Node) ir.Node {
	if conv, ok := n.(*ir.ConvExpr); ok && (conv.Op() == ir.OCONV || conv.Op() == ir.OCONVNOP) && len(conv.Init()) == 0 {
		return conv.X
	}
	return n
}

func sameReceiveIndex(a, b ir.Node) bool {
	a, b = receiveOperand(a), receiveOperand(b)
	return a == b || bound(a, -1) >= 0 && bound(a, -1) == bound(b, -1)
}
