// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/internal/src"
	"go/constant"
	"maps"
)

func (c *checker) cleanup(pos src.XPos, from int, moved ir.Node) ir.Nodes {
	var list ir.Nodes
	for i := len(c.heap) - 1; i >= from; i-- {
		p := c.heap[i]
		if p == moved {
			continue
		}
		if p.Type().IsMap() {
			list = append(list, typecheck.Stmt(ir.NewUnaryExpr(pos, ir.OCLEAR, p)))
			continue
		}
		if record := c.growing[p]; record != nil {
			list = append(list, dropSlice(pos, record))
			continue
		}
		if bytes, ok := c.fixed[p]; ok {
			addr := typecheck.Expr(ir.NewUnaryExpr(pos, ir.OSPTR, p))
			list = append(list, typecheck.Call(pos, typecheck.LookupRuntime("ownershipFree", p.Type().Elem()),
				[]ir.Node{addr, ir.NewUintptr(pos, bytes)}, false))
			continue
		}
		slot := c.dropSlot(p)
		t := p.Type().Elem()
		drop := typecheck.Call(pos, typecheck.LookupRuntime("ownershipFree", t),
			[]ir.Node{slot, ir.NewUintptr(pos, t.Size())}, false)
		if c.guarded[p] {
			live := ir.NewBinaryExpr(pos, ir.ONE, slot, ir.NewNilExpr(pos, p.Type()))
			drop = typecheck.Stmt(ir.NewIfStmt(pos, live, ir.Nodes{drop}, nil))
		}
		list = append(list, drop)
	}
	return list
}

func (c *checker) block(list ir.Nodes) ir.Nodes {
	c.depth++
	start := len(c.heap)
	firstBinding := len(c.bindings)
	for i, n := range list {
		list[i] = c.stmt(n, true)
	}
	if c.depth == 1 && !c.dead {
		list = append(list, c.deferredCalls()...)
	}
	if len(c.heap) > start {
		list = append(list, c.cleanup(list[len(list)-1].Pos(), start, nil)...)
		c.heap = c.heap[:start]
	}
	// Retire stack owners and slice views as well as heap owners. A later
	// IR node may only borrow a name whose declaring block is still live.
	for _, p := range c.bindings[firstBinding:] {
		delete(c.live, p)
		delete(c.borrowRoots, p)
	}
	c.bindings = c.bindings[:firstBinding]
	c.depth--
	return list
}

func (c *checker) loop(body ir.Nodes, defers *rangeDefers, root *ir.Name) ir.Nodes {
	dead := c.dead
	c.loops = append(c.loops, loopScope{depth: c.depth, firstOwner: len(c.heap), defers: defers, rangeRoot: root})
	body = c.block(body)
	c.loops = c.loops[:len(c.loops)-1]
	c.dead = dead // the loop may execute zero times
	return body
}

// A name is definitely live after an if when it is live on every incoming
// path that can reach the following statement. Inner declarations have
// already been retired by block.
func (c *checker) branches(n *ir.IfStmt) {
	entry, dead := maps.Clone(c.live), c.dead
	entryPinned := maps.Clone(c.pinned)
	n.Body = c.block(n.Body)
	thenLive, thenDead := c.live, c.dead
	thenPinned := c.pinned

	c.live, c.dead = entry, dead
	c.pinned = entryPinned
	n.Else = c.block(n.Else)
	switch {
	case thenDead:
		// Only the else path can reach the next statement.
	case c.dead:
		c.live, c.dead = thenLive, false
		c.pinned = thenPinned
	default:
		// A pending defer on either incoming path can use the owner.
		if c.pinned == nil {
			c.pinned = thenPinned
		} else {
			maps.Copy(c.pinned, thenPinned)
		}
		for p := range c.live {
			if thenLive[p] == 0 {
				delete(c.live, p)
			}
		}
	}
}

// The frontend attaches the comma-ok read to the first result of a
// parallel assignment. Check its operands where the frontend put them.
func (c *checker) pairRead(n *ir.AssignListStmt, direct bool) {
	if len(n.Lhs) != 2 {
		reject(n, "unsupported statement "+n.Op().String())
		return
	}
	for _, v := range n.Lhs {
		p, ok := v.(*ir.Name)
		if !ok || !ir.IsBlank(p) && !scalar(p.Type()) {
			reject(n, "unsupported statement "+n.Op().String())
			return
		}
		c.write(p)
	}
	if n.Op() == ir.OAS2MAPR {
		c.mapIndex(n.Rhs[0].(*ir.IndexExpr))
		return
	}
	if n.Op() == ir.OAS2 && len(n.Rhs) == 2 {
		// InitExpr wraps a bare result in a no-op conversion. A named
		// scalar result may already have an implicit conversion.
		first, ok := n.Rhs[0].(*ir.ConvExpr)
		if ok && (first.Op() == ir.OCONVNOP || first.Op() == ir.OCONV) && scalar(first.Type()) {
			if init := first.Init(); len(init) == 1 && (init[0].Op() == ir.OAS2MAPR || init[0].Op() == ir.OAS2RECV) {
				init[0] = c.stmt(init[0], direct)
				c.value(first.X)
				c.value(n.Rhs[1])
				return
			}
		}
	}
	reject(n, "unsupported statement "+n.Op().String())
}

func (c *checker) stmt(n ir.Node, allowOwner bool) ir.Node {
	// The initializer and both branches share the lexical scope of an if.
	// Retire its bindings after the join, including on early exits.
	if cond, ok := n.(*ir.IfStmt); ok && len(cond.Init()) != 0 {
		body := append(ir.TakeInit(cond), cond)
		return typecheck.Stmt(ir.NewBlockStmt(cond.Pos(), c.block(body)))
	}
	if ret, ok := n.(*ir.ReturnStmt); ok && c.resultWrapper(ret) {
		c.dead = true
		return n
	}
	for i, init := range n.Init() {
		n.Init()[i] = c.stmt(init, false)
	}
	switch n := n.(type) {
	case *ir.GoDeferStmt:
		if n.Op() == ir.ODEFER {
			return c.deferCall(n)
		}
		return c.spawn(n)
	case *ir.Decl:
		if c.stored[n.X] != nil {
			return n
		}
		if n.X.Type().IsChan() {
			// Keep the declaration until its make has been checked.
			as, ok := n.X.Defn.(*ir.AssignStmt)
			if !ok || as.Y == nil || as.Y.Op() != ir.OMAKECHAN {
				reject(n, "channel declaration requires a defining make")
			}
			return n
		}
		if !plain(n.X.Type()) && !pointer(n.X.Type()) && !view(n.X.Type()) && !localMapType(n.X.Type()) {
			reject(n, "unsupported local type")
		}
	case *ir.SendStmt:
		if c.shared != nil && n.Chan == c.shared {
			if n.Chan.Type().Elem().IsPtr() {
				p := sentOwner(c.fn, n)
				if !allowOwner || p == nil {
					reject(n, "pointer send requires a named heap owner")
					return n
				}
				if _, slot, ok := c.move(n, p); !ok {
					return n
				} else if slot < 0 {
					// Placement must have established the drop slot that the
					// exchange transfers or restores on cancellation.
					reject(n, "pointer send requires a heap owner")
					return n
				}
				return c.exchangePointer(n, p, true)
			}
			c.value(n.Value)
			return c.exchange(n, n.Value, nil)
		}
		return c.sendLocal(n, allowOwner)
	case *ir.AssignStmt:
		if name, ok := n.X.(*ir.Name); ok {
			if p := c.stored[name]; p != nil && n == p.Definition {
				return n
			}
		}
		if n.X.Type() != nil && n.X.Type().IsChan() {
			return c.makeLocalChannel(n, allowOwner)
		}
		if recv, ok := n.Y.(*ir.UnaryExpr); ok && recv.Op() == ir.ORECV {
			return c.receiveLocal(n, recv, ir.Nodes{n.X}, allowOwner)
		}
		if n.X.Type() != nil && n.X.Type().IsMap() {
			c.makeLocalMap(n, allowOwner)
			return n
		}
		if idx, ok := n.X.(*ir.IndexExpr); ok && idx.Op() == ir.OINDEXMAP {
			c.mapIndex(idx)
			c.value(n.Y)
			return n
		}
		if ir.IsBlank(n.X) && relaySource(n.Y) != nil {
			if len(n.Y.Init()) != 0 {
				reject(n.Y, "unsupported pointer relay initializer")
				return n
			}
			c.call(n.Y.(*ir.CallExpr), false)
			return n
		}
		if n.X.Type() != nil && n.X.Type().IsPtr() {
			bound := c.bind(n, allowOwner)
			if p, ok := n.X.(*ir.Name); ok {
				if slot := c.newCaptureDrop(p); slot != nil {
					save := typecheck.Stmt(ir.NewAssignStmt(n.Pos(), slot, p))
					return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), ir.Nodes{bound, save}))
				}
			}
			return bound
		} else if n.X.Type() != nil && view(n.X.Type()) {
			return c.sliceAssign(n, allowOwner)
		} else {
			c.write(n.X)
			if n.Y != nil {
				c.value(n.Y)
			}
		}
	case *ir.AssignListStmt:
		if n.Op() == ir.OAS2RECV {
			return c.receiveLocal(n, n.Rhs[0].(*ir.UnaryExpr), n.Lhs, allowOwner)
		}
		if n.Op() == ir.OAS2 && len(n.Rhs) != 0 {
			if inner := resultCallInit(n.Rhs[0]); inner != nil {
				c.assignCallResults(n, inner)
				return n
			}
		}
		c.pairRead(n, allowOwner)
	case *ir.UnaryExpr:
		switch n.Op() {
		case ir.OCLOSE:
			return c.closeLocal(n, allowOwner)
		case ir.ORECV:
			return c.receiveLocal(n, n, nil, allowOwner)
		}
		if n.Op() == ir.OCLEAR {
			c.localMap(n.X)
		} else {
			reject(n, "unsupported statement "+n.Op().String())
		}
	case *ir.AssignOpStmt:
		if recv, ok := n.Y.(*ir.UnaryExpr); ok && recv.Op() == ir.ORECV {
			return c.compoundReceive(n, recv, allowOwner)
		}
		if !arithmetic(n.AsOp) {
			reject(n, "unsupported assignment operator")
		}
		if idx, ok := n.X.(*ir.IndexExpr); ok && idx.Op() == ir.OINDEXMAP {
			c.mapIndex(idx)
		} else {
			c.write(n.X)
		}
		c.value(n.Y)
	case *ir.IfStmt:
		c.value(n.Cond)
		c.branches(n)
	case *ir.ForStmt:
		if n.Cond != nil {
			c.value(n.Cond)
		}
		if n.Post != nil {
			n.Post = c.stmt(n.Post, false)
		}
		n.Body = c.loop(n.Body, nil, nil)
	case *ir.RangeStmt:
		var root *ir.Name
		switch {
		case view(n.X.Type()):
			root = c.borrow(n.X).root
		case n.X.Type().IsArray():
			c.place(n.X)
		case n.X.Type().IsInteger():
			c.value(n.X)
		default:
			reject(n, "unsupported range operand")
		}
		for _, dst := range []ir.Node{n.Key, n.Value} {
			if dst != nil && !ir.IsBlank(dst) {
				if !scalar(dst.Type()) {
					reject(dst, "range requires scalar destinations")
					continue
				}
				c.write(dst)
			}
		}
		defers := c.prepareRangeDefers(n)
		n.Body = c.loop(n.Body, defers, root)
		if defers != nil {
			defers.finish(n)
		}
	case *ir.BranchStmt:
		c.dead = true
		if (n.Op() != ir.OBREAK && n.Op() != ir.OCONTINUE) || n.Label != nil || len(c.loops) == 0 {
			reject(n, "unsupported branch")
		} else if drops := c.cleanup(n.Pos(), c.loops[len(c.loops)-1].firstOwner, nil); len(drops) != 0 {
			return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), append(append(ir.TakeInit(n), drops...), n)))
		}
	case *ir.BlockStmt:
		n.List = c.block(n.List)
	case *ir.ReturnStmt:
		c.dead = true
		if c.fn.Type().NumResults() > 1 {
			// Let ordinary return lowering assign all result slots together.
			// Staging individual operands before a defer or drop can change
			// the values observed by later operands and named results.
			if len(c.defers) != 0 || len(c.heap) != 0 {
				reject(n, "multiple-result return requires an exit without cleanup or defer")
				return n
			}
			for _, v := range n.Results {
				if ir.Any(v, func(x ir.Node) bool { return x.Op() == ir.OCALLFUNC || x.Op() == ir.OCALLINTER }) {
					reject(v, "assign call results before a multiple-result return")
					return n
				}
				c.value(v)
			}
			return n
		}
		var moved ir.Node
		var prefix ir.Nodes
		for i, v := range n.Results {
			if v.Type().IsPtr() {
				source := v
				if arg := relaySource(v); arg != nil && len(v.Init()) == 0 {
					c.call(v.(*ir.CallExpr), false)
					source = arg
				}
				for _, p := range c.heap {
					if source == p && c.live[p] > 0 {
						moved = p
						break
					}
				}
				if moved == nil && !returnsFormal(c.fn, v) && !c.acquire(v, true) {
					reject(v, "cannot return a borrow or stack owner")
					continue
				}
				if v.Op() == ir.ONEW {
					v = heapNew(v)
					n.Results[i] = v
				}
			} else {
				c.value(v)
			}
			if len(c.defers) != 0 {
				// A deferred call may observe or modify a named result.
				result := c.fn.Type().Result(i).Nname.(*ir.Name)
				prefix = append(prefix, typecheck.Stmt(ir.NewAssignStmt(v.Pos(), result, v)))
				n.Results[i] = result
			} else if len(c.heap) != 0 {
				tmp := typecheck.TempAt(v.Pos(), c.fn, v.Type())
				prefix = append(prefix, typecheck.Stmt(ir.NewAssignStmt(v.Pos(), tmp, v)))
				n.Results[i] = tmp
			}
		}
		if len(n.Results) == 0 && c.fn.Type().NumResults() != 0 {
			reject(n, "a result must be returned explicitly")
		}
		prefix = append(prefix, c.deferredCalls()...)
		prefix = append(prefix, c.cleanup(n.Pos(), 0, moved)...)
		if len(prefix) != 0 {
			prefix = append(prefix, n)
			return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), append(ir.TakeInit(n), prefix...)))
		}
	case *ir.CallExpr:
		if n.Op() == ir.ODELETE {
			c.localMap(n.Args[0])
			c.mapMetadata(n.Args[0], &n.RType)
			c.value(n.Args[1])
			return n
		}
		if n.Op() == ir.OPRINT || n.Op() == ir.OPRINTLN {
			if len(n.Args) != 1 || !ir.IsConst(n.Args[0], constant.String) {
				reject(n, "print requires one constant string")
				break
			}
			s := ir.StringVal(n.Args[0])
			if n.Op() == ir.OPRINTLN {
				s += "\n"
			}
			write := typecheck.Call(n.Pos(), typecheck.LookupRuntime("ownershipWrite"), []ir.Node{ir.NewString(n.Pos(), s)}, false)
			write.(ir.InitNode).SetInit(ir.TakeInit(n))
			return write
		}
		c.call(n, false)
		if n.Type() != nil && n.Type().IsPtr() && relaySource(n) == nil {
			reject(n, "discarded owner")
		}
	default:
		reject(n, "unsupported statement "+n.Op().String())
	}
	return n
}
