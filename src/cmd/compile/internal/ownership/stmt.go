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
	"slices"
)

func freePointer(pos src.XPos, slot *ir.Name) ir.Node {
	t := slot.Type().Elem()
	return typecheck.Call(pos, typecheck.LookupRuntime("ownershipFree", t),
		[]ir.Node{slot, ir.NewUintptr(pos, t.Size())}, false)
}

func dropPointer(pos src.XPos, slot *ir.Name, guarded bool) ir.Node {
	drop := freePointer(pos, slot)
	if !guarded {
		return drop
	}
	live := ir.NewBinaryExpr(pos, ir.ONE, slot, ir.NewNilExpr(pos, slot.Type()))
	return typecheck.Stmt(ir.NewIfStmt(pos, live, ir.Nodes{drop}, nil))
}

func dropList(pos src.XPos, p *ir.Name) ir.Node {
	return typecheck.Call(pos, typecheck.LookupRuntime("ownershipFreeList"), ir.Nodes{p}, false)
}

func dropString(pos src.XPos, p *ir.Name) ir.Node {
	return typecheck.Call(pos, typecheck.LookupRuntime("ownershipFreeString"),
		ir.Nodes{typecheck.Conv(p, types.Types[types.TSTRING])}, false)
}

func (c *checker) dropMap(pos src.XPos, p *ir.Name) ir.Node {
	drop := ir.NewUnaryExpr(pos, ir.OCLEAR, p)
	if identityMap(p.Type()) {
		keys := localKeys(typecheck.Target, p)
		if keys.Drops == nil {
			keys.Drops = make(map[*ir.UnaryExpr]bool)
		}
		keys.Drops[drop] = true
	}
	if c.localLife.defs[p] != nil {
		if c.localLife.tables == nil {
			c.localLife.tables = make(map[ir.Node]*ir.Name)
		}
		c.localLife.tables[drop] = p
	}
	return typecheck.Stmt(drop)
}

func dropFixedSlice(pos src.XPos, p *ir.Name, bytes int64) ir.Node {
	addr := typecheck.Expr(ir.NewUnaryExpr(pos, ir.OSPTR, p))
	return typecheck.Call(pos, typecheck.LookupRuntime("ownershipFree", p.Type().Elem()), []ir.Node{addr, ir.NewUintptr(pos, bytes)}, false)
}

// A scope can own the entire current stack without leaving the
// function. Only a frame exit discharges pending deferred arguments
// or transfers a result to the caller.
type cleanupExit struct {
	first int
	frame bool
	moved ir.NameSet
}

func scopeExit(first int) cleanupExit { return cleanupExit{first: first} }
func frameExit(moved *ir.Name) cleanupExit {
	e := cleanupExit{frame: true}
	if moved != nil {
		e.moved.Add(moved)
	}
	return e
}

func (c *checker) cleanup(pos src.XPos, exit cleanupExit) ir.Nodes {
	var list ir.Nodes
	if exit.frame {
		for _, slot := range slices.Backward(c.deferredDrops) {
			if record := c.growing[slot]; record != nil {
				list.Append(dropSlice(pos, record))
			} else {
				list.Append(dropPointer(pos, slot, true))
			}
		}
	}
	for i := len(c.heap) - 1; i >= exit.first; i-- {
		p := c.heap[i]
		if exit.moved.Has(p) {
			continue
		}
		list = c.appendDrop(list, pos, p)
	}
	if !c.checkCleanup(list, exit) {
		base.ErrorfAt(pos, 0, "ownership: inconsistent release sequence at scope exit")
	}
	return list
}

// Emit the same destruction sequence at last use and on scope exits.
// For an owning slice, drain the initialized elements before retiring
// their backing storage. Nothing may run between these two operations.
func (c *checker) appendDrop(list ir.Nodes, pos src.XPos, p *ir.Name) ir.Nodes {
	switch {
	case p.Type().IsString():
		return append(list, dropString(pos, p))
	case c.listStorage[p] != nil:
		return append(list, dropList(pos, p))
	case p.Type().IsMap():
		return append(list, c.dropMap(pos, p))
	case c.growing[p] != nil:
		if ownsElements(p.Type()) {
			elem := p.Type().Elem()
			drain := typecheck.LookupRuntime(elementDestructor(p.Type()), elem)
			args := ir.Nodes{p, ir.NewUintptr(pos, elem.Elem().Size())}
			list = append(list, typecheck.Call(pos, drain, args, false))
		}
		return append(list, dropSlice(pos, c.growing[p]))
	default:
		if bytes, ok := c.fixed[p]; ok {
			return append(list, dropFixedSlice(pos, p, bytes))
		}
		return append(list, dropPointer(pos, c.dropSlot(p), c.guarded[p]))
	}
}

// block starts a control-flow body. A plain nested scope introduces
// bindings and cleanup, but it cannot skip or repeat a channel operation.
func (c *checker) block(list ir.Nodes) ir.Nodes {
	outer := c.controlDepth
	c.controlDepth = c.depth + 1
	list = c.scope(list)
	c.controlDepth = outer
	return list
}

// lastUses finds the last statement that may read a local allocation.
// Charge every borrow to each of its possible origins, including views
// selected on distinct incoming edges. A branch or loop counts as one
// statement on its normal edge. Exceptional exits within it still clean
// up the whole frame.
func (c *checker) lastUses(list ir.Nodes) map[int][]*ir.Name {
	if len(list) < 2 || len(c.localLife.defs) == 0 && len(c.growing) == 0 && len(c.strings) == 0 && len(c.buffers.owned) == 0 && c.listRoots == nil && len(c.frame) == 0 {
		return nil
	}
	var last map[*ir.Name]int
	var order []*ir.Name
	record := func(x *ir.Name, i int) {
		if last == nil {
			last = make(map[*ir.Name]int)
		}
		order = append(order, x)
		last[x] = i
	}
	for i, n := range list {
		if as, ok := n.(*ir.AssignListStmt); ok && len(c.strings) != 0 {
			for _, x := range tupleTextOwners(as) {
				if c.strings[x] == as && c.stringRoots[x] == x {
					record(x, i)
				}
			}
		}
		for _, src := range frameSources(n) {
			x := src.owner
			track := x != nil && c.frame[x] == n && view(x.Type()) && c.promoted[x] == localSlice
			if as, ok := n.(*ir.AssignStmt); ok && !track {
				buffer := x != nil && c.buffers.owned[x] == x && x.Defn == as
				_, grows := c.growing[x]
				array := x != nil && stringList(x.Type()) && listDefinition(as, x) && (grows || c.listRoots[x] == x)
				elements := x != nil && grows && ownsElements(x.Type()) && emptyPointerSlice(as, x)
				private := x != nil && grows && c.promoted[x] == localSlice && c.frame[x] == nil && privateSliceDecl(as, x)
				track = c.localLife.defs[x] == as || private || buffer || array || elements || c.strings[x] == as && c.stringRoots[x] == x
			}
			if track {
				record(x, i)
			}
		}
		if last == nil {
			continue
		}
		use := func(root *ir.Name) {
			if _, ok := last[root]; ok {
				last[root] = i
			}
		}
		var visit func(ir.Node) bool
		visit = func(v ir.Node) bool {
			if x, ok := v.(*ir.Name); ok {
				use(x)
				use(c.localLife.roots[x])
				use(c.listRoots[x])
				use(c.stringRoots[x])
				use(c.buffers.owned[x])
				use(c.reborrows[x].root)
				if selected := c.joined[x]; selected != nil {
					for root := range selected.roots {
						use(root)
					}
				}
				for _, root := range c.backingRoots[x] {
					use(root)
				}
			}
			return ir.DoChildrenWithHidden(v, visit)
		}
		visit(n)
	}
	// Break ties in reverse acquisition order. A final statement
	// already has ordinary scope cleanup on its fallthrough edge.
	var drops map[int][]*ir.Name
	for _, p := range slices.Backward(order) {
		if at := last[p]; at+1 < len(list) {
			if drops == nil {
				drops = make(map[int][]*ir.Name)
			}
			drops[at] = append(drops[at], p)
		}
	}
	return drops
}

// End only a local obligation. Exits inside the statement already
// include cleanup for the entire live frame. Later exits must retain
// the relative order of all surviving acquisitions.
func (c *checker) retireLocal(out ir.Nodes, at ir.Node, p *ir.Name, start int) ir.Nodes {
	private := view(p.Type()) && (c.frame[p] == nil || zeroSliceLocal(p)) && c.promoted[p] == localSlice && c.growing[p] != nil && c.buffers.owned[p] != p
	if !private && !p.Type().IsString() && !stringList(p.Type()) && !p.Type().IsMap() && !ownsElements(p.Type()) {
		return append(out, c.retireOwner(at, p))
	}
	i := slices.Index(c.heap, p)
	if i < start || c.live[p] != c.depth {
		reject(at, "release outside its declaring scope")
		return out
	}
	if p.Type().IsSlice() && c.listStorage[p] == nil && c.growing[p] == nil {
		reject(at, "missing slice storage")
		return out
	}
	first := len(out)
	out = c.appendDrop(out, at.Pos(), p)
	if private || i != len(c.heap)-1 || p.Type().IsMap() {
		if c.earlyDrops == nil {
			c.earlyDrops = make(map[ir.Node]*ir.Name)
		}
		c.earlyDrops[out[first]] = p
	}
	c.heap = slices.Delete(c.heap, i, i+1)
	delete(c.live, p)
	return out
}

func (c *checker) scope(list ir.Nodes) ir.Nodes {
	c.depth++
	mark := c.markBounds()
	start := len(c.heap)
	firstBinding := len(c.bindings)
	var expanded ir.Nodes
	startList := 0
	last := c.lastUses(list)
	tests := c.bindingTests(list)
	for i := 0; i < len(list); i++ {
		n := list[i]
		if c.workers.phases.resume[n] {
			// Cancellation precedes argument evaluation and any new
			// owners introduced by this statement.
			expanded = append(expanded, list[startList:i]...)
			request := c.computeGuard(n.Pos())
			if input := c.workers.phases.inputs[n]; input.name != nil {
				request = input.guard(n.Pos(), request)
			}
			expanded = append(expanded, request)
			startList = i
		}
		// Check standalone lookups at their original position. They
		// still participate in frame and last-use cleanup below.
		held := false
		if j := tests[i]; j != 0 {
			cond := list[j].(*ir.IfStmt)
			if c.ownerSlots != nil && c.ownerSlots.guards[n] == cond {
				held = c.holdEntry(n, list[i+1:j], cond)
			} else if receive := c.optionalPointer(n, cond); receive != nil {
				list[i] = receive
				continue
			}
		}
		if !held {
			if n.Op() == ir.OAS && i+1 < len(list) && list[i+1].Op() == ir.OAS {
				if c.takePointer(n.(*ir.AssignStmt), list[i+1].(*ir.AssignStmt), list[:i]) {
					i++
					continue
				}
			}
			if _, ok := n.(*ir.ForStmt); ok && i > 0 {
				c.scanStatement(list[i-1], &list[i])
			} else {
				c.stmt(&list[i], true)
			}
		}
		// Expose generated failure edges in the same statement list
		// as their live allocations. Keep the entire initializer in
		// source order, including declarations and earlier operands.
		// A loop post or a short-circuit operand is not a list entry.
		if c.frame != nil {
			if prefix := takeFrameGuards(list[i]); len(prefix) != 0 {
				expanded = append(expanded, list[startList:i]...)
				expanded = append(expanded, prefix...)
				startList = i
			}
		}
		if as, ok := n.(*ir.AssignStmt); ok && c.savedViews[as] != nil {
			root := c.savedViews[as]
			dst, _ := as.X.(*ir.Name)
			if c.live[root] != 1 || c.borrowRoots[dst] != root || c.growing[root] == nil || c.promoted[root] != localSlice || list[i] != as {
				reject(as, "cannot retain slice view across growth")
			} else {
				expanded = append(expanded, list[startList:i+1]...)
				if len(c.loops) == 0 {
					expanded = append(expanded, c.retainSlice(dst, root, c.growing[root], nil)...)
				} else if slot := c.loopViews[root]; slot != nil {
					expanded = append(expanded, c.retainSlice(dst, root, c.growing[root], slot)...)
				} else {
					reject(as, "missing release slot for a repeated slice view")
				}
				startList = i + 1
			}
		}
		// A nested defer can preserve an argument past the
		// enclosing block. Publish its cleanup at function scope,
		// without disturbing the stack indices of nested blocks.
		if c.depth == 1 && len(c.deferredDrops) != 0 {
			c.heap = append(c.heap, c.deferredDrops...)
			c.deferredDrops = nil
		}
		if len(c.fixed) != 0 {
			for _, src := range frameSources(n) {
				p, rhs := src.owner, src.value
				if rhs == nil || c.frame[p] != n || !view(p.Type()) || c.growing[p] == nil {
					continue
				}
				expanded = append(expanded, list[startList:i+1]...)
				if stop := receiveStop(rhs); stop != nil {
					drops := append(c.cleanup(n.Pos(), frameExit(nil)), ir.NewReturnStmt(n.Pos(), nil))
					expanded = append(expanded, typecheck.Stmt(ir.NewIfStmt(n.Pos(), stop, drops, nil)))
				} else {
					expanded = append(expanded, adoptStorage(p, c.growing[p], c.fixed[p]))
				}
				startList = i + 1
			}
		}
		if drops := last[i]; len(drops) != 0 && !c.dead {
			expanded = append(expanded, list[startList:i+1]...)
			for _, p := range drops {
				// A saved header can remain observable during deferred calls
				// or across growth. Its record belongs to frame cleanup.
				if c.retainedSlices[p] || c.pinned[p] || c.observed[p] || c.resultSlices.Has(p) && c.live[p] == 0 {
					continue
				}
				local := c.localLife.defs[p] != nil
				if local && (c.live[p] != c.depth || c.guarded[p] || c.slotDepth[p] != 0 || c.borrowRoots[p] != nil || slices.Index(c.heap, p) < start) {
					continue
				}
				first := len(expanded)
				expanded = c.retireLocal(expanded, n, p, start)
				if local && first < len(expanded) {
					if c.localLife.drops == nil {
						c.localLife.drops = make(map[ir.Node]*ir.Name)
					}
					c.localLife.drops[expanded[first]] = p
					if branch, ok := n.(*ir.IfStmt); ok {
						if c.localLife.branches == nil {
							c.localLife.branches = make(map[ir.Node]*ir.IfStmt)
						}
						c.localLife.branches[expanded[first]] = branch
					}
				}
			}
			startList = i + 1
		}
	}
	if expanded != nil {
		list = append(expanded, list[startList:]...)
	}
	if c.depth == 1 && !c.dead {
		list = append(list, c.deferredCalls()...)
	}
	if len(c.heap) > start {
		list = append(list, c.cleanup(list[len(list)-1].Pos(), cleanupExit{first: start, frame: c.depth == 1})...)
		c.heap = c.heap[:start]
	}
	// Retire stack owners and slice views as well as heap owners. A later
	// IR node may only borrow a name whose declaring block is still live.
	for _, p := range c.bindings[firstBinding:] {
		delete(c.live, p)
		delete(c.borrowRoots, p)
	}
	c.bindings = c.bindings[:firstBinding]
	// A lexical block ends the lifetimes of its own locals. Facts
	// established about outer headers on the continuing edge remain
	// true until the enclosing straight-line region ends.
	if c.depth > c.controlDepth {
		mark.lengths = len(c.extentStack)
	}
	c.restoreBounds(mark)
	c.depth--
	return list
}

// Keep setup after the last guard attached to its operation. In
// particular, the record for a runtime-sized slice is initialized
// only on the success edge and belongs to that exact acquisition.
func takeFrameGuards(n ir.Node) ir.Nodes {
	switch n.Op() {
	case ir.OAS, ir.OAS2, ir.OASOP, ir.OIF, ir.OSWITCH:
		init := n.Init()
		for i := len(init); i > 0; i-- {
			if op := init[i-1].Op(); op == ir.OBLOCK || op == ir.OIF {
				n.(ir.InitNode).SetInit(init[i:])
				return init[:i:i]
			}
		}
	}
	return nil
}

func (c *checker) loop(n ir.Node, defers *rangeDefers, root *ir.Name) {
	charge := c.charged[n]
	c.enterLoop(n, root)
	if loop, ok := n.(*ir.ForStmt); ok {
		// The condition can fail on a later trip with empty slots.
		c.loopLengths(loop)
		c.guardLoop(loop)
		if loop.Cond != nil {
			c.value(loop.Cond)
		}
	}
	entry := c.ownerState.clone()
	var entered bool
	c.loops = append(c.loops, loopScope{depth: c.depth, firstOwner: len(c.heap), defers: defers, rangeRoot: root})
	switch n := n.(type) {
	case *ir.ForStmt:
		c.loops[len(c.loops)-1].label = n.Label
		mark := len(c.indices)
		lo, mid, header := c.bisection(n)
		if mid != nil {
			c.indices = append(c.indices, indexFact{mid, nil}, indexFact{mid, header})
		} else {
			c.loopIndices(n)
		}
		counter, span := counterInterval(c.fn, n)
		limits := len(c.intLimits)
		if counter != nil {
			// The same non-wrapping interval bounds allocation sizes
			// and arguments saved inside this iteration. The post
			// statement invalidates both endpoints.
			c.intLimits = append(c.intLimits, intLimit{x: counter, low: int64(span.lo), high: int64(span.hi)})
			// An interval with a literal endpoint is nonempty on entry.
			// A limit inferred from a length only bounds possible iterations.
			_, end := counterBound(n.Cond.(*ir.BinaryExpr), true, counter)
			entered = bound(end, -1) >= 0
		}
		if _, known := c.arrayIndices.indexIntervals[counter]; counter != nil && !known {
			c.arrayIndices.set(counter, span)
		} else {
			counter = nil
		}
		n.Body = c.guardedBlock(n.Body, n.Cond, true)
		c.intLimits = c.intLimits[:limits]
		delete(c.arrayIndices.indexIntervals, counter)
		c.indices = c.indices[:mark]
		c.loopPost(n)
		if base.Errors() == 0 && c.canSuspend() && !LoopProgress(c.fn, n) {
			// Every trip enters here, before any iteration-local
			// allocation. A continue, including a labeled one, runs
			// the post and condition before returning to this point.
			poll := typecheck.Call(n.Pos(), typecheck.LookupRuntime("ownershipYield"), nil, false)
			n.Body.Prepend(c.cancelGuard(poll))
		} else if charge && base.Errors() == 0 {
			c.chargeLoop(n.Pos(), &n.Body)
		}
		if lo != nil {
			c.indices = append(c.indices, indexFact{lo, nil})
		}
	case *ir.RangeStmt:
		c.loops[len(c.loops)-1].label = n.Label
		c.loopLengths(n)
		entered = bound(n.X, 0) > 0
		mark := c.markBounds()
		c.rangeLengths(n)
		n.Body = c.block(n.Body)
		c.restoreBounds(mark)
		c.loopPost(n)
		if charge && base.Errors() == 0 {
			c.chargeLoop(n.Pos(), &n.Body)
		}
	}
	c.loopExit(n, entry)
	if entered && !c.dead && len(c.growing) > 0 {
		c.loopAppends(n)
	}
}

// A direct transfer at the end of an arm leaves no path to the join.
func exitsArm(body ir.Nodes) bool {
	if len(body) > 0 {
		switch body[len(body)-1].Op() {
		case ir.ORETURN, ir.OBREAK, ir.OCONTINUE:
			return true
		}
	}
	return false
}

// A return or continue cannot carry a shortened header to the next
// statement. A break can carry one past an enclosing switch, even when
// the arm ends with an unconditional continue on its other paths.
func leavesIteration(body ir.Nodes) bool {
	// The front end keeps an explicit block around an else body.
	tail := body
	for len(tail) != 0 {
		block, ok := tail[len(tail)-1].(*ir.BlockStmt)
		if !ok {
			break
		}
		tail = block.List
	}
	if !exitsArm(tail) {
		return false
	}
	for _, stmt := range body {
		if ir.Any(stmt, func(n ir.Node) bool { return n.Op() == ir.OBREAK }) {
			return false
		}
	}
	return true
}

// A name is definitely live after an if when it is live on every incoming
// path that can reach the following statement. Inner declarations have
// already been retired by block.
func (c *checker) branches(n *ir.IfStmt) {
	entry := c.ownerState.clone()
	g := c.receiveGuards[n]
	c.presentOn(n.Cond, true, func(p *ir.Name) { c.live[p] = c.slotDepth[p] })
	if g.owner != nil && !g.negated {
		c.live[g.owner] = c.depth
	}
	// A shortening assignment in one arm cannot affect an index in
	// its sibling. Save incoming bounds only for mutable headers.
	var bounds []savedExtent
	thenLeaves := len(c.resliced) != 0 && leavesIteration(n.Body)
	elseLeaves := len(c.resliced) != 0 && leavesIteration(n.Else)
	if len(n.Else) != 0 || thenLeaves {
		for x := range c.resliced {
			if e := c.extents[x]; e != (extent{}) {
				bounds = append(bounds, savedExtent{x, e})
			}
		}
	}
	n.Body = c.guardedBlock(n.Body, n.Cond, true)
	for i, s := range bounds {
		bounds[i].old = c.extents[s.x]
		c.setExtent(s.x, s.old)
	}
	then := c.ownerState
	c.ownerState = entry
	c.presentOn(n.Cond, false, func(p *ir.Name) { c.live[p] = c.slotDepth[p] })
	if g.owner != nil && g.negated {
		c.live[g.owner] = c.depth
	}
	n.Else = c.guardedBlock(n.Else, n.Cond, false)
	// Intersect only the paths that can still reach this point.
	for _, s := range bounds {
		switch {
		case thenLeaves && then.dead:
			// The else path already has the right bounds.
		case elseLeaves && c.dead:
			c.setExtent(s.x, s.old)
		default:
			c.setExtent(s.x, s.old.common(c.extents[s.x]))
		}
	}
	// Only the continuing edge can reach the rest of this block.
	if then.dead != c.dead {
		arm := n.Body
		if then.dead {
			arm = n.Else
		}
		c.edgeLengths(n.Cond, !then.dead, func(x *ir.Name, limit int64) {
			c.survivingLength(x, limit, arm)
		})
	}
	c.ownerState.join(then, c.depth)
}

func (c *checker) copyOperand(n ir.Node) {
	if c.plainLiteral(n) {
		return
	}
	if smallAggregate(n.Type()) {
		// A selected comma-ok receive can leave an identity
		// conversion around the value temporary in its winning arm.
		if conv, ok := n.(*ir.ConvExpr); ok && conv.Op() == ir.OCONVNOP && len(conv.Init()) == 0 && types.Identical(conv.X.Type(), conv.Type()) {
			c.copyOperand(conv.X)
			return
		}
		if c.readTable(n) {
			return
		}
		if call, ok := n.(*ir.CallExpr); ok && call.Op() == ir.OCALLFUNC && len(call.Init()) == 0 && !call.GoDefer {
			c.call(call, false)
			return
		}
		c.place(n)
		return
	}
	if idx, ok := n.(*ir.IndexExpr); ok && idx.Op() == ir.OINDEXMAP && EmptyStruct(n.Type()) {
		c.mapIndex(idx)
		return
	}
	c.wordOperand(n)
}

// The frontend attaches a comma-ok read to the first result of a
// parallel assignment. Check its operands where the frontend put them.
func (c *checker) scalarAssignment(n *ir.AssignListStmt, direct bool) {
	if len(n.Lhs) != 2 && (n.Op() != ir.OAS2 || len(n.Rhs) != len(n.Lhs)) {
		reject(n, "unsupported statement "+n.Op().String())
		return
	}
	// A parallel scalar store has the same write effects as its individual
	// destinations. Keep the assignment intact so order can save indices
	// and operands before the first store. Map writes have separate lowering.
	for _, v := range n.Lhs {
		if !ir.IsBlank(v) && (!copyableStore(v) || v.Op() == ir.OINDEXMAP) {
			reject(n, "unsupported statement "+n.Op().String())
			return
		}
		c.write(v)
	}
	if n.Op() == ir.OAS2MAPR {
		c.mapIndex(n.Rhs[0].(*ir.IndexExpr))
		return
	}
	if n.Op() == ir.OAS2 && len(n.Rhs) == 2 {
		// InitExpr wraps a bare result in a no-op conversion. A named
		// scalar result may already have an implicit conversion.
		first, ok := n.Rhs[0].(*ir.ConvExpr)
		if ok && (first.Op() == ir.OCONVNOP || first.Op() == ir.OCONV) && wordValue(first.Type()) {
			if init := first.Init(); len(init) == 1 && (init[0].Op() == ir.OAS2MAPR || init[0].Op() == ir.OAS2RECV) {
				c.stmt(&init[0], direct)
				c.copyOperand(first.X)
				c.value(n.Rhs[1])
				return
			}
		}
	}
	if n.Op() == ir.OAS2 && len(n.Lhs) == len(n.Rhs) {
		for _, v := range n.Rhs {
			c.copyOperand(v)
		}
		return
	}
	reject(n, "unsupported statement "+n.Op().String())
}

// Keep scalar loop declarations on the for statement for loopvar's
// per-iteration capture analysis. Only a resource declaration needs a
// separate cleanup scope. Each owner slot lives across iterations.
func loopOwnerInit(n ir.Node) bool {
	if n.Op() != ir.OFOR {
		return false
	}
	for _, init := range n.Init() {
		switch as := init.(type) {
		case *ir.AssignStmt:
			if as.Def && !ir.IsBlank(as.X) && !plain(as.X.Type()) {
				return true
			}
		case *ir.AssignListStmt:
			if as.Def && pointerAssignment(as) {
				return true
			}
		}
	}
	return false
}

func (c *checker) stmt(slot *ir.Node, allowOwner bool) {
	n := *slot
	if cond, ok := n.(*ir.IfStmt); ok && (c.borrowEntry(cond) || c.borrowLookup(cond)) {
		return
	}
	// Initializer bindings live through the join. Publish the enclosing
	// block before checking any of its statements. Reassignment queries
	// walk the function body and must still see every initializer write
	// while checking the condition, the arms and nested control flow.
	if len(n.Init()) != 0 && (n.Op() == ir.OIF || n.Op() == ir.OSWITCH || loopOwnerInit(n)) {
		block := ir.NewBlockStmt(n.Pos(), append(ir.TakeInit(n), n))
		*slot = block
		block.List = c.block(block.List)
		*slot = typecheck.Stmt(block)
		return
	}
	*slot = c.lowerStmt(n, allowOwner)
}

func (c *checker) lowerStmt(n ir.Node, allowOwner bool) ir.Node {
	if ret, ok := n.(*ir.ReturnStmt); ok && c.resultWrapper(ret) {
		c.dead = true
		return n
	}
	for i := range n.Init() {
		c.stmt(&n.Init()[i], false)
	}
	if call, ok := n.(*ir.CallExpr); ok {
		if c.canGuard(allowOwner) && eagerCall(call) {
			// A fallible value and every earlier call must complete
			// before checking ordinary arguments. Keep both kinds of
			// exit visible even when lowering replaces the final call.
			c.guardValue(call, allowOwner)
			prefix := ir.TakeInit(call)
			if sites := eagerFaults(call.Args); len(sites) != 0 {
				c.recordDerefs(sites)
				prefix = append(prefix, c.faultGuard(sites))
			}
			if len(prefix) != 0 {
				return typecheck.Stmt(ir.NewBlockStmt(call.Pos(), append(prefix, c.callStmt(call))))
			}
		}
		return c.callStmt(call)
	}
	c.guardValue(n, allowOwner)
	n = c.guardFault(n, allowOwner)
	switch n := n.(type) {
	case *ir.GoDeferStmt:
		if n.Op() == ir.ODEFER {
			return c.deferCall(n)
		}
		return c.spawn(n)
	case *ir.Decl:
		if slot := c.timers.slots[n.X]; slot != nil {
			n.X = slot
			return n
		}
		if len(c.loops) == 0 && n.X.Addrtaken() {
			c.deferSlots.Add(n.X)
		}
		if c.stored[n.X] != nil || rowBinding(n.X) != nil {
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
		if !plain(n.X.Type()) && !stackRecord(n.X.Type()) && !recordReceiver(n.X.Type()) && !c.stringSlot(n.X) && !pointer(n.X.Type()) && !view(n.X.Type()) && !stringList(n.X.Type()) && !ownsElements(n.X.Type()) && !localMapType(n.X.Type()) {
			reject(n, "unsupported local type")
		}
	case *ir.SendStmt:
		if c.shared[n.Chan] {
			if fixedSlice(n.Chan.Type().Elem()) {
				return c.sendSlice(n, allowOwner)
			}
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
				return c.exchangePointer(n, n.Chan, p, true)
			}
			c.wordOperand(n.Value)
			return c.exchange(n, n.Chan, n.Value, nil)
		}
		return c.sendLocal(n, allowOwner)
	case *ir.AssignStmt:
		if x, ok := n.X.(*ir.Name); ok && c.timers.slots[x] != nil && x.Defn == n {
			call := n.Y.(*ir.CallExpr)
			return ir.InitExpr(ir.TakeInit(n), c.startDeadline(c.timers.slots[x], call.Args[0]))
		}
		if x, ok := n.X.(*ir.Name); ok && c.deadlines[x] != nil {
			return c.startDeadline(c.deadlines[x], n.Y)
		}
		if x, ok := n.X.(*ir.Name); ok && rowBinding(x) == n {
			c.bindLookup(x, n)
			return n
		}
		if x, ok := n.X.(*ir.Name); ok && c.cursors[x] && (advanceStep(n, x) != 0 || stringRebind(n, x)) {
			if !c.advance(n, x) {
				reject(n, "cannot prove string cursor movement")
			}
			return n
		}
		if x, ok := n.X.(*ir.Name); ok && c.joined[x] != nil {
			c.bindJoined(n, x, c.joined[x])
			return n
		}
		if x, ok := n.X.(*ir.Name); ok && c.strings[x] == n {
			if !allowOwner {
				reject(n, "owned string requires a lexical declaration")
				return n
			}
			c.bindString(x, n)
			return n
		}
		if allowOwner && c.bindRecord(n) {
			return n
		}
		if c.ownerSlots != nil {
			if p := c.ownerSlots.drops[n]; p != nil {
				return c.dropOwnerSlot(n, p)
			}
		}
		if name, ok := n.X.(*ir.Name); ok {
			if c.fn.IsPackageInit() && (privateTable(name) && constantTable(n.Y) || (c.tables[name] != nil || staticRecord(name) || packageText(name) || staticTable(name)) && name.Defn == n) {
				return n
			}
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
		if idx, ok := n.X.(*ir.IndexExpr); ok && idx.Op() == ir.OINDEX && stringList(idx.X.Type()) {
			return c.storeList(n, idx)
		}
		if idx, ok := n.X.(*ir.IndexExpr); ok && idx.Op() == ir.OINDEX && pointerSlice(idx.X.Type()) {
			return c.replacePointerElement(n, idx, allowOwner)
		}
		if idx, ok := n.X.(*ir.IndexExpr); ok && idx.Op() == ir.OINDEXMAP {
			c.mapStore(idx)
			c.mapIndex(idx)
			if pointer(idx.Type()) {
				return c.storeEntry(n, idx, allowOwner)
			}
			c.wordOperand(n.Y)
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
			if allowOwner && n.Y == nil && c.reserveOwner(n) {
				return n
			}
			if p := replacementSlot(n); allowOwner && p != nil {
				return c.replace(n, ir.Nodes{p}, ir.Nodes{n.Y})
			}
			bound := c.bind(n, allowOwner)
			if p, ok := n.X.(*ir.Name); ok {
				if slot := c.newCaptureDrop(p); slot != nil {
					save := typecheck.Stmt(ir.NewAssignStmt(n.Pos(), slot, p))
					return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), ir.Nodes{bound, save}))
				}
			}
			return bound
		} else if stringList(n.X.Type()) {
			if x, ok := n.X.(*ir.Name); ok {
				if _, grows := c.growing[x]; grows {
					return c.growList(n, x, allowOwner)
				}
				if n.Y != nil && (n.Y.Op() == ir.OMAKESLICE || listCall(n.Y) != nil) {
					c.acquireList(n, x, allowOwner)
					return n
				}
			}
			c.bindList(n, allowOwner)
			return n
		} else if ownsElements(n.X.Type()) {
			return c.pointerSliceAssign(n, allowOwner)
		} else if n.X.Type() != nil && view(n.X.Type()) {
			return c.sliceAssign(n, allowOwner)
		} else {
			c.write(n.X)
			if idx, ok := n.Y.(*ir.IndexExpr); ok && idx.Op() == ir.OINDEX && idx.Type().IsStruct() && plain(idx.Type()) && view(idx.X.Type()) {
				if !c.readTable(idx) {
					c.place(idx)
				}
				return n
			}
			if n.Y != nil {
				if sharedTransfer(n) {
					c.place(n.Y)
				} else {
					c.copyOperand(n.Y)
				}
			}
		}
	case *ir.AssignListStmt:
		if n.Op() == ir.OAS2RECV {
			return c.receiveLocal(n, n.Rhs[0].(*ir.UnaryExpr), n.Lhs, allowOwner)
		}
		// A comma-ok receive on a worker channel may cancel the
		// entire frame. Expose that edge in the statement list instead
		// of burying it in the first result's conversion. Only remove
		// temporaries proved to have no other evaluation effects.
		if len(c.frame) != 0 {
			if recv := frameReceive(c.fn, n); recv != nil && c.shared[recv.X] {
				return c.commaReceive(n, recv.X)
			}
		}
		if recv := optionalReceive(n); recv != nil {
			if allowOwner && ir.IsBlank(n.Lhs[0]) {
				if c.shared[recv.X] {
					return c.discardPointer(n, recv.X)
				}
				return c.receiveLocal(n, recv, n.Lhs, true)
			}
			if c.shared[recv.X] {
				reject(n, "test the receive status before using either binding")
				return n
			}
		}
		if n.Op() == ir.OAS2 && len(n.Rhs) != 0 {
			if inner := resultCallInit(n.Rhs[0]); inner != nil {
				if !allowOwner && tupleTextOwners(n) != nil {
					reject(n, "owned string result requires a direct assignment")
					return n
				}
				if call := ownedSliceTuple(n); call != nil {
					c.adoptSliceTuple(n, inner, call, allowOwner)
				} else {
					c.assignCallResults(n, inner)
				}
				return n
			}
		}
		if allowOwner {
			if swap := c.pointerSwap(n); swap != nil {
				return swap
			}
		}
		if allowOwner && pointerAssignment(n) {
			if c.rotateFrame(n) {
				return n
			}
			return c.replace(n, n.Lhs, n.Rhs)
		}
		c.scalarAssignment(n, allowOwner)
	case *ir.UnaryExpr:
		switch n.Op() {
		case ir.OPANIC:
			return c.localPanic(n)
		case ir.OCLOSE:
			if c.shared[n.X] {
				if !c.protocol.closes[n] {
					reject(n, "cannot prove exclusive close and safe receives on shared channel")
					return n
				}
				return closeShared(n)
			}
			return c.closeLocal(n, allowOwner)
		case ir.ORECV:
			return c.receiveLocal(n, n, nil, allowOwner)
		}
		if n.Op() != ir.OCLEAR {
			reject(n, "unsupported statement "+n.Op().String())
		} else if n.X.Type().IsSlice() {
			c.bulkSlice(n.X, true)
		} else {
			c.mapMutation(n.X)
			c.localMap(n.X)
		}
	case *ir.BinaryExpr:
		if n.Op() != ir.OCOPY {
			reject(n, "unsupported statement "+n.Op().String())
		} else {
			c.copySlice(n)
		}
	case *ir.AssignOpStmt:
		if recv, ok := n.Y.(*ir.UnaryExpr); ok && recv.Op() == ir.ORECV {
			return c.compoundReceive(n, recv, allowOwner)
		}
		if !arithmetic(n.AsOp) || n.X.Type().IsString() {
			reject(n, "unsupported assignment operator")
		}
		if idx, ok := n.X.(*ir.IndexExpr); ok && idx.Op() == ir.OINDEXMAP {
			c.mapStore(idx)
			c.mapIndex(idx)
		} else {
			c.write(n.X)
		}
		c.value(n.Y)
		n.Y = c.shiftCount(n.AsOp, n.Y)
	case *ir.IfStmt:
		c.checkCondition(n)
		c.branches(n)
		// Check both arms before simplifying a provable header test.
		if result, known := headerOrder(n.Cond); known {
			n.Cond = typecheck.Conv(ir.NewBool(n.Cond.Pos(), result), n.Cond.Type())
		}
	case *ir.SelectStmt:
		return c.selectStmt(n)
	case *ir.SwitchStmt:
		c.switchStmt(n)
	case *ir.ForStmt:
		c.loop(n, nil, nil)
	case *ir.RangeStmt:
		if c.shared[n.X] {
			return c.drain(n)
		}
		var root *ir.Name
		switch {
		case c.tableLoans.view(n.X):
			// Iteration copies a header with a program-lifetime backing string.
			if _, ok := n.X.(*ir.SliceExpr); ok {
				c.listView(n.X)
			}
		case stringList(n.X.Type()):
			c.rangeList(n)
			return n
		case n.X.Type().IsMap():
			if clear := c.clearRange(n); clear != nil {
				return clear
			}
			c.rangeMap(n)
			return n
		case rowSlice(n.X.Type()):
			c.rangeRows(n)
			return n
		case pointerSlice(n.X.Type()):
			c.rangePointers(n)
			return n
		case c.tables.global(n.X) || rowTable(n.X) || sharedScalarSlice(n.X):
			// A frozen slice and its backing array live for the
			// whole program. No local owner needs to be pinned.
		case view(n.X.Type()):
			if x, ok := c.rangeBytes(n); ok {
				root = x
			} else if !c.temporarySlice(n.X, false) {
				root = c.borrow(n.X).root
			}
		case n.X.Type().IsArray():
			if !c.plainLiteral(n.X) && !c.readTable(n.X) {
				c.place(n.X)
			}
		case n.X.Type().IsInteger(), n.X.Type().IsString():
			c.value(n.X)
		default:
			reject(n, "unsupported range operand")
		}
		for _, dst := range []ir.Node{n.Key, n.Value} {
			if dst != nil && !ir.IsBlank(dst) {
				if !scalar(dst.Type()) {
					if x, ok := dst.(*ir.Name); ok && x == n.Value && n.Def && x.Defn == n && c.stringSlot(x) && !x.Addrtaken() && c.tableLoans.view(n.X) {
						continue
					}
					if x, ok := dst.(*ir.Name); ok && rowIteration(x) == n {
						continue
					}
					// A new pointer-free iteration value is a copy, even
					// when the source belongs to a frozen table.
					if x, ok := dst.(*ir.Name); ok && x == n.Value && n.Def && x.Defn == n &&
						x.Curfn == c.fn && !x.Addrtaken() && smallAggregate(x.Type()) {
						continue
					}
					reject(dst, "range requires scalar destinations or a fresh pointer-free copy")
					continue
				}
				c.write(dst)
			}
		}
		defers := c.prepareRangeDefers(n)
		c.loop(n, defers, root)
		if defers != nil {
			defers.finish(n, c.signals)
		}
		if c.workers.stackLoops[n] {
			return withCycleStacks(n)
		}
	case *ir.LabelStmt:
		// The frontend binds structured labels to their statements.
		// Goto remains unsupported, so labels introduce no extra edges.
		return n
	case *ir.BranchStmt:
		first, ok := c.branch(n)
		if !ok {
			reject(n, "unsupported branch")
			return n
		}
		c.dead = true
		if drops := c.cleanup(n.Pos(), scopeExit(first)); len(drops) != 0 {
			return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), append(append(ir.TakeInit(n), drops...), n)))
		}
	case *ir.BlockStmt:
		if allowOwner {
			n.List = c.scope(n.List)
		} else {
			n.List = c.block(n.List)
		}
	case *ir.ReturnStmt:
		c.dead = true
		if returnsOwnedSlice(c.fn) {
			return c.transferSlice(n)
		}
		if c.signals[c.fn] != nil && !c.signals.owner(c.fn) && !c.signals.value(c.fn) {
			n.Results = ir.Nodes{ir.NewZero(n.Pos(), c.fn.Type().Result(0).Type)}
		}
		if c.fn.Type().NumResults() > 1 {
			return c.tupleReturn(n)
		}
		var moved *ir.Name
		var prefix ir.Nodes
		for i, v := range n.Results {
			if typecheck.Target.OwnershipSummaries[c.fn].View.Dynamic {
				c.returnView(n, v)
			} else if returnsList(c.fn) {
				moved = c.transferList(v)
			} else if ownsString(c.fn) {
				moved = c.transferText(v)
			} else if v.Type().IsPtr() && rowLookup(c.fn) {
				c.returnRow(v)
			} else if v.Type().IsPtr() && elementLookup(c.fn) {
				if !ir.IsNil(v) {
					root := lookupElement(c.fn, v)
					if root == nil || c.borrow(v).root != root {
						reject(v, "expected an element borrowed from the slice parameter")
					}
				}
			} else if v.Type().IsPtr() && frozenLookup(c.fn) {
				if !ir.IsNil(v) {
					if p, ok := v.(*ir.Name); !ok || c.live[p] != -1 || c.tables.row(c.fn, v) == nil || c.tables[p] == nil {
						reject(v, "expected a live frozen table row")
					}
				}
			} else if fact := typecheck.Target.OwnershipSummaries[c.fn]; v.Type().IsPtr() && fact.Result == fieldResult {
				l := c.borrow(v)
				if l.root == nil || l.root != c.fn.Type().Param(firstDataParam(c.fn)).Nname || l.lo != int64(fact.FieldOffset) || l.hi-l.lo != v.Type().Elem().Size() {
					reject(v, "invalid returned field borrow")
				}
			} else if v.Type().IsPtr() {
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
				c.copyOperand(v)
			}
			// A cancellation flag is a compiler literal. No defer can
			// observe it. Keep it visible for the final return audit.
			if typecheck.Target.OwnershipCancel[c.fn] {
				continue
			}
			if len(c.defers) != 0 {
				// A deferred call may observe or modify a named result.
				result := c.fn.Type().Result(i).Nname.(*ir.Name)
				prefix = append(prefix, typecheck.Stmt(ir.NewAssignStmt(v.Pos(), result, v)))
				n.Results[i] = result
			} else if len(c.heap) != 0 && !borrowedResultHeader(c.fn, i, v) {
				tmp := typecheck.TempAt(v.Pos(), c.fn, v.Type())
				prefix = append(prefix, typecheck.Stmt(ir.NewAssignStmt(v.Pos(), tmp, v)))
				n.Results[i] = tmp
			}
		}
		if len(n.Results) == 0 && !copyResults(c.fn.Type()) {
			reject(n, "a result must be returned explicitly")
		}
		prefix = append(prefix, c.deferredCalls()...)
		prefix = append(prefix, c.cleanup(n.Pos(), frameExit(moved))...)
		if len(prefix) != 0 {
			prefix = append(prefix, n)
			return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), append(ir.TakeInit(n), prefix...)))
		}
	default:
		reject(n, "unsupported statement "+n.Op().String())
	}
	return n
}

func (c *checker) callStmt(n *ir.CallExpr) ir.Node {
	if slot := c.changeTimer(n); slot != nil {
		return timerChange(n, slot)
	}
	if n.Op() == ir.ODELETE {
		c.mapMutation(n.Args[0])
		c.localMap(n.Args[0])
		c.mapMetadata(n.Args[0], &n.RType)
		c.checkMapKey(n.Args[0], n.Args[1])
		return n
	}
	if n.Op() == ir.OPRINT || n.Op() == ir.OPRINTLN {
		c.printValues(n)
		return n
	}
	if fn := directTarget(n); typecheck.Target.OwnershipCancel[fn] {
		c.checkedCall(n, false)
		return c.cancelGuard(n)
	}
	if fn := directTarget(n); fn != nil && !n.GoDefer && len(n.Init()) == 0 && fn.Type().NumResults() > 1 && plainResults(fn.Type()) {
		return c.discardValues(n, fn)
	}
	c.call(n, false)
	if fn := directTarget(n); sleepFunction(fn) {
		return c.sleep(n, fn)
	}
	if fn := directTarget(n); c.signals[fn] != nil {
		if c.signals.value(fn) {
			reject(n, "panicking helper requires a checked value use")
			return n
		}
		if c.signals.owner(fn) {
			reject(n, "discarded owner")
			return n
		}
		n.SetType(fn.Type().Result(0).Type)
		return typecheck.Stmt(ir.NewIfStmt(n.Pos(), n, c.unwind(n, panicOrigin{callee: fn}), nil))
	}
	if n.Type() != nil && n.Type().IsPtr() && relaySource(n) == nil {
		reject(n, "discarded owner")
	}
	return n
}

// A branch releases the suffix acquired since entry to its actual
// target. Intervening scopes are left without joining their normal
// exits. A plain break chooses the innermost loop or switch.
func (c *checker) branch(n *ir.BranchStmt) (int, bool) {
	switch n.Op() {
	case ir.OBREAK:
		for s := c.switchScope; s != nil; s = s.outer {
			if n.Label == nil {
				if s.loops != len(c.loops) {
					break
				}
			} else if n.Label != s.label {
				continue
			}
			s.exit.join(c.ownerState, s.depth)
			return s.firstOwner, true
		}
	case ir.OCONTINUE:
	default:
		return 0, false
	}
	for i := len(c.loops) - 1; i >= 0; i-- {
		if n.Label == nil || c.loops[i].label == n.Label {
			l := &c.loops[i]
			if n.Op() == ir.OBREAK {
				l.exit.join(c.ownerState, l.depth)
			} else {
				l.next.join(c.ownerState, l.depth)
			}
			return l.firstOwner, true
		}
	}
	return 0, false
}
