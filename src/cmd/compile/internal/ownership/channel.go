// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
	"go/constant"
	"internal/abi/ownershipabi"
	"slices"
)

// A private channel can advance only in its defining control-flow body. Its head and
// occupancy are consequently known at every operation, even when the block
// itself runs repeatedly. Only the queued scalar values need runtime storage.
type localChannel struct {
	slots                 *ir.Name
	owners                []*ir.Name // pending pointer transfers, in FIFO order
	capacity, head, count int64
	closed                bool
}

// Use the original operand for evaluation. An immutable source is
// only a proof. StaticValue can strip conversions that change the
// sign, so never infer bounds from a different representation.
func (c *checker) channelCapacity(n ir.Node) bool {
	if low, high := c.capacityBounds(n); low && high {
		return true
	}
	v := ir.StaticValue(n)
	if v == n || !types.Identical(v.Type(), n.Type()) {
		return false
	}
	low, high := c.capacityBounds(v)
	return low && high
}

// Prove the lower and upper limits independently. In min(len(s), k)
// every operand must be nonnegative but only one needs an upper bound.
// The converse applies to max. Only descend through the expression,
// never recursively expanding local definitions.
func (c *checker) capacityBounds(n ir.Node) (nonnegative, limited bool) {
	t := n.Type()
	if !t.IsInteger() || t.IsUntyped() {
		return false, false
	}
	if !t.IsSigned() && t.Size() <= 4 {
		return true, true
	}
	limit := ir.OwnershipRange{High: ownershipabi.MaxBuffered}
	if c.provesRange(n, &limit) {
		return true, true
	}
	switch n.Op() {
	case ir.OMIN, ir.OMAX:
		isMin := n.Op() == ir.OMIN
		nonnegative, limited = isMin, !isMin
		for _, arg := range n.(*ir.CallExpr).Args {
			lo, hi := c.capacityBounds(arg)
			if isMin {
				nonnegative = nonnegative && lo
				limited = limited || hi
			} else {
				nonnegative = nonnegative || lo
				limited = limited && hi
			}
		}
		return nonnegative, limited
	case ir.OCONV:
		from := n.(*ir.ConvExpr).X.Type()
		if from.IsInteger() && !from.IsUntyped() && !from.IsSigned() && from.Size() <= 4 && from.Size() < t.Size() {
			return true, true
		}
	case ir.OAND:
		if k := bound(n.(*ir.BinaryExpr).Y, -1); k >= 0 {
			return true, k <= limit.High
		}
	case ir.OLEN, ir.OCAP:
		x := n.(*ir.UnaryExpr).X
		if x.Type().IsChan() {
			// Both private and shared makes enforce a compatible bound.
			return true, true
		}
		if n.Op() == ir.OLEN && x.Type().IsSlice() {
			k := taskSliceLength(ir.StaticValue(x))
			return true, k >= 0 && k <= limit.High
		}
		return true, false
	}
	return !t.IsSigned(), false
}

func (c *checker) makeLocalChannel(n *ir.AssignStmt, direct bool) ir.Node {
	p, named := n.X.(*ir.Name)
	mk, made := n.Y.(*ir.MakeExpr)
	if index, shared := c.workers.channels[p]; shared && c.depth == 1 && direct && !c.shared[p] && named && made &&
		p.Defn == n && p.Class == ir.PAUTO && !p.Addrtaken() && !p.IsClosureVar() &&
		mk.Op() == ir.OMAKECHAN && len(mk.Init()) == 0 &&
		(mk.Len == nil || len(mk.Len.Init()) == 0) && handoffElement(p.Type().Elem()) {
		// An omitted size can appear as an untyped zero. Resolve
		// literals before asking the target for any representation.
		var capacity ir.Node
		if k := bound(mk.Len, 0); k >= 0 && k <= ownershipabi.MaxBuffered {
			capacity = ir.NewUintptr(n.Pos(), k)
		} else if c.channelCapacity(mk.Len) {
			c.value(mk.Len)
			capacity = typecheck.Conv(mk.Len, types.Types[types.TUINTPTR])
		} else {
			reject(n, "cannot prove shared channel capacity is nonnegative and within the allocation limit")
			return n
		}
		if c.shared == nil {
			c.shared = make(map[ir.Node]bool)
		}
		c.shared[p] = true
		var size int64
		if elem := p.Type().Elem(); elem.IsPtr() {
			size = elem.Elem().Size()
		}
		n.Y = sharedChan(n.Pos(), p.Type(), index, len(c.workers.channels), capacity, size)
		return n
	}
	if !direct || !named || p.Class != ir.PAUTO || p.Curfn != c.fn || p.Defn != n ||
		p.Addrtaken() || p.IsClosureVar() || c.channels[p] != nil ||
		!made || mk.Op() != ir.OMAKECHAN || len(mk.Init()) != 0 ||
		mk.Len == nil || len(mk.Len.Init()) != 0 || !handoffElement(p.Type().Elem()) {
		reject(n, "channel requires a fresh private buffered make with scalar elements or owned pointers")
		return n
	}
	// A private queue needs an exact size. Only discard the operand
	// when it is a literal or a read of an immutable local bound to
	// that literal. A conversion may change the sign of the value.
	capacity := bound(mk.Len, -1)
	if x, ok := mk.Len.(*ir.Name); ok && x.Class == ir.PAUTO && x.Curfn == c.fn {
		if v := ir.StaticValue(x); v.Type() == x.Type() {
			c.value(x)
			capacity = bound(v, -1)
		}
	}
	elem := p.Type().Elem()
	// Charge at least one byte per slot to keep the same finite bound
	// for zero-sized signals without dividing by zero.
	if capacity <= 0 || capacity > ownershipabi.StackSize/max(1, elem.Size()) {
		reject(n, "channel capacity must be a positive constant within the checked stack limit")
		return n
	}
	if c.channels == nil {
		c.channels = make(map[*ir.Name]*localChannel)
	}
	ch := &localChannel{capacity: capacity}
	if !elem.IsPtr() && !EmptyStruct(elem) {
		ch.slots = typecheck.TempAt(n.Pos(), c.fn, types.NewArray(elem, capacity))
	}
	c.channels[p] = ch
	c.declare(p)
	if ch.slots == nil {
		// Pointer sends create individual bindings. A signal only needs a count.
		return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), ir.TakeInit(n)))
	}
	// No slot is read before a send in this execution of the block.
	return ir.InitExpr(ir.TakeInit(n), typecheck.Stmt(ir.NewBlockStmt(n.Pos(), nil)))
}

func (c *checker) localChannelOp(op, x ir.Node, direct bool) *localChannel {
	p, ok := x.(*ir.Name)
	if !ok || c.channels[p] == nil || c.live[p] == 0 {
		reject(op, "channel operation requires an initialized private channel")
		return nil
	}
	// Scalar slots belong to the channel. A queued owner instead uses a
	// temporary whose drop must remain in the channel's lexical scope.
	ch := c.channels[p]
	if !direct || c.live[p] < c.controlDepth || x.Type().Elem().IsPtr() && c.live[p] != c.depth {
		reject(op, "channel operation must be a direct statement in the defining block")
		return nil
	}
	return ch
}

func (ch *localChannel) slot(pos src.XPos, index int64) ir.Node {
	return typecheck.Expr(ir.NewIndexExpr(pos, ch.slots, ir.NewInt(pos, index)))
}

func (c *checker) sendLocal(n *ir.SendStmt, direct bool) ir.Node {
	ch := c.localChannelOp(n, n.Chan, direct)
	if ch == nil {
		return n
	}
	if ch.closed || ch.count == ch.capacity {
		reject(n, "channel send may block or send on a closed channel")
		return n
	}
	if n.Chan.Type().Elem().IsPtr() {
		return c.enqueueOwner(ch, n)
	}
	// The send value, including len(ch), is evaluated before enqueue.
	c.wordOperand(n.Value)
	if ch.slots == nil {
		ch.count++
		return ir.InitExpr(ir.TakeInit(n), typecheck.Stmt(ir.NewBlockStmt(n.Pos(), nil)))
	}
	slot := ch.slot(n.Pos(), (ch.head+ch.count)%ch.capacity)
	ch.count++
	return ir.InitExpr(ir.TakeInit(n), typecheck.Stmt(ir.NewAssignStmt(n.Pos(), slot, n.Value)))
}

func (c *checker) closeLocal(n *ir.UnaryExpr, direct bool) ir.Node {
	ch := c.localChannelOp(n, n.X, direct)
	if ch == nil {
		return n
	}
	if ch.closed {
		reject(n, "channel is already closed")
		return n
	}
	ch.closed = true
	return ir.InitExpr(ir.TakeInit(n), typecheck.Stmt(ir.NewBlockStmt(n.Pos(), nil)))
}

// compoundReceive uses the same receive and cancellation edge as t = <-ch.
// A named integer has no address computation to evaluate before the receive.
// Shared workers receive only scalar arguments or a unique heap owner through
// their channel, so they cannot modify the local destination while it waits.
func (c *checker) compoundReceive(n *ir.AssignOpStmt, recv *ir.UnaryExpr, direct bool) ir.Node {
	x, ok := n.X.(*ir.Name)
	if !ok || x.Curfn != c.fn || (x.Class != ir.PAUTO && x.Class != ir.PPARAM && x.Class != ir.PPARAMOUT) ||
		!x.Type().IsInteger() || !types.Identical(x.Type(), recv.Type()) {
		reject(n, "compound receive requires a named local integer of the channel element type")
		return n
	}
	if !receiveArithmetic(n.AsOp) {
		reject(n, "unsupported compound receive operator; receive into a local first")
		return n
	}
	c.write(x)
	value := typecheck.TempAt(recv.Pos(), c.fn, recv.Type())
	as := typecheck.Stmt(ir.NewAssignStmt(recv.Pos(), value, recv))
	body := ir.TakeInit(n)
	body = append(body, c.receiveLocal(as, recv, ir.Nodes{value}, direct))
	n.Y = value
	return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), append(body, n)))
}

func (c *checker) receiveLocal(n ir.Node, recv *ir.UnaryExpr, dst ir.Nodes, direct bool) ir.Node {
	if as, ok := n.(*ir.AssignStmt); ok && direct && receiveIndex(as) != nil {
		return c.receiveStore(as, recv)
	}
	if c.shared[recv.X] {
		return c.receiveShared(n, recv, dst, direct)
	}
	ch := c.localChannelOp(recv, recv.X, direct)
	if ch == nil {
		return n
	}
	if n != recv && len(recv.Init()) != 0 {
		reject(recv, "unsupported channel receive initializer")
		return n
	}
	if recv.Type().IsPtr() {
		return c.dequeueOwner(ch, n, recv, dst)
	}
	for _, d := range dst {
		p, ok := d.(*ir.Name)
		if !ok || !ir.IsBlank(p) && !wordValue(p.Type()) {
			reject(d, "channel receive requires named value destinations")
			return n
		}
		c.write(p)
	}
	ready := ch.count != 0
	if !ready && !ch.closed {
		reject(recv, "channel receive may block")
		return n
	}
	head := ch.head
	if ready {
		ch.head = (head + 1) % ch.capacity
		ch.count--
	}
	if n == recv { // discarded receive
		return ir.InitExpr(ir.TakeInit(n), typecheck.Stmt(ir.NewBlockStmt(n.Pos(), nil)))
	}
	// Keep the original assignment so names declared by a receive still
	// refer to their defining statement. The frontend's parallel assignment
	// also preserves repeated targets and conversions to named booleans.
	value := ir.NewZero(n.Pos(), recv.Type())
	if ready && ch.slots != nil {
		value = ch.slot(n.Pos(), head)
	}
	if as, ok := n.(*ir.AssignStmt); ok {
		as.Y = value
	} else {
		as := n.(*ir.AssignListStmt)
		as.SetOp(ir.OAS2)
		as.Rhs = ir.Nodes{value, ir.NewBool(n.Pos(), ready)}
	}
	n.SetTypecheck(0)
	return typecheck.Stmt(n)
}

func (c *checker) channelQuery(n, x ir.Node) {
	p, ok := x.(*ir.Name)
	if ok && c.shared[p] {
		// A worker can change the occupancy while the caller is parked.
		// Read the channel at the query site, after checking its operand.
		return
	}
	if !ok || c.channels[p] == nil || c.live[p] == 0 {
		reject(n, "channel query requires an initialized private channel")
		return
	}
	if c.channelQueries == nil {
		c.channelQueries = make(map[ir.Node]int64)
	}
	ch := c.channels[p]
	value := ch.count
	if n.Op() == ir.OCAP {
		value = ch.capacity
	}
	if prior, found := c.channelQueries[n]; found && prior != value {
		reject(n, "channel query has inconsistent queue state")
		return
	}
	c.channelQueries[n] = value
}

func (c *checker) finishChannels() {
	if len(c.channels) == 0 && c.shared == nil {
		return
	}
	var replace func(ir.Node) ir.Node
	replace = func(n ir.Node) ir.Node {
		if decl, ok := n.(*ir.Decl); ok {
			if c.shared[decl.X] {
				return n
			}
			if ch := c.channels[decl.X]; ch != nil {
				if ch.slots == nil {
					return typecheck.Stmt(ir.NewBlockStmt(decl.Pos(), nil))
				}
				decl.X = ch.slots
			}
		}
		if (n.Op() == ir.OLEN || n.Op() == ir.OCAP) && c.shared[n.(*ir.UnaryExpr).X] {
			ch := typecheck.ConvNop(n.(*ir.UnaryExpr).X, types.Types[types.TUNSAFEPTR])
			return typecheck.Call(n.Pos(), typecheck.LookupRuntime("ownershipChanInfo"), ir.Nodes{ch, ir.NewBool(n.Pos(), n.Op() == ir.OCAP)}, false)
		}
		if v, ok := c.channelQueries[n]; ok {
			return ir.NewBasicLit(n.Pos(), n.Type(), constant.MakeInt64(v))
		}
		if as, ok := n.(*ir.AssignStmt); ok && c.shared[as.X] && as.X.(*ir.Name).Defn == as {
			for i, init := range n.Init() {
				n.Init()[i] = replace(init)
			}
			// Keep the generated handle conversion, but lower queries
			// in the capacity expression before the make executes.
			conv, ok := as.Y.(*ir.ConvExpr)
			if !ok || conv.Op() != ir.OCONVNOP || !conv.Type().IsChan() {
				reject(as, "missing shared channel initialization")
				return n
			}
			ir.EditChildren(conv, replace)
			return n
		}
		// The unsafe.Pointer conversion is the compiler-generated argument
		// to ownershipExchange. User code cannot import unsafe.
		if conv, ok := n.(*ir.ConvExpr); ok && c.shared != nil && conv.Op() == ir.OCONVNOP &&
			conv.Type().Kind() == types.TUNSAFEPTR && c.shared[conv.X] && len(conv.Init()) == 0 {
			return n
		}
		if n.Type() != nil && n.Type().IsChan() {
			if c.shared[n] {
				reject(n, "unsupported use of the shared channel")
			} else {
				reject(n, "unsupported use of a private channel")
			}
			return n
		}
		ir.EditChildren(n, replace)
		return n
	}
	for i, n := range c.fn.Body {
		c.fn.Body[i] = replace(n)
	}
}

// A queued pointer owns its allocation even if execution leaves the block
// before a receive. Use a fresh compiler temporary per send so a subsequent
// enqueue cannot overwrite an owner that has already left the queue.
func (c *checker) enqueueOwner(ch *localChannel, send *ir.SendStmt) ir.Node {
	p := sentOwner(c.fn, send)
	if p == nil || c.live[p] != c.depth || c.dropSlot(p) != p || !slices.Contains(c.heap, p) {
		reject(send, "private pointer send requires a live owner in the channel block")
		return send
	}
	slot := typecheck.TempAt(send.Pos(), c.fn, p.Type())
	as := ir.NewAssignStmt(send.Pos(), slot, p)
	slot.Defn = as
	as.Def = true
	as.SetInit(ir.TakeInit(send))
	if c.frame[p] != nil {
		c.frame[slot] = as
	}
	ch.owners = append(ch.owners, slot)
	ch.count++
	return c.bind(typecheck.Stmt(as).(*ir.AssignStmt), true)
}

func (c *checker) dequeueOwner(ch *localChannel, n ir.Node, recv *ir.UnaryExpr, dst ir.Nodes) ir.Node {
	if len(dst) == 2 && ir.IsBlank(dst[0]) && optionalReceive(n) == recv {
		return c.discardQueued(ch, n, n.(*ir.AssignListStmt))
	}
	if len(n.Init()) == 0 && (n == recv || len(dst) == 1 && ir.IsBlank(dst[0])) {
		return c.discardQueued(ch, n, nil)
	}
	if len(ch.owners) == 0 {
		reject(n, "private pointer receive requires a queued owner")
		return n
	}
	as, ok := n.(*ir.AssignStmt)
	if !ok || len(dst) != 1 || len(recv.Init()) != 0 {
		reject(n, "private pointer receive requires a fresh local owner")
		return n
	}
	p, ok := as.X.(*ir.Name)
	if !ok || p.Defn != as || p.Class != ir.PAUTO || p.Curfn != c.fn || p.Addrtaken() ||
		!types.Identical(p.Type(), ch.owners[0].Type()) {
		reject(n, "private pointer receive requires a fresh local owner")
		return n
	}
	if _, captured := c.captureDrops[p]; captured {
		reject(n, "cannot capture a private pointer receive")
		return n
	}
	as.Y = ch.owners[0]
	ch.owners = ch.owners[1:]
	ch.count--
	return c.bind(as, true)
}

// A private queue owns a fresh temporary in this same block for each
// pending message. Retire only the head, even when it is not the most
// recently acquired owner. The status is known at compile time.
func (c *checker) discardQueued(ch *localChannel, n ir.Node, pair *ir.AssignListStmt) ir.Node {
	ready := len(ch.owners) != 0
	if !ready && !ch.closed {
		reject(n, "private pointer receive requires a queued owner")
		return n
	}
	body := ir.TakeInit(n)
	if ready {
		slot := ch.owners[0]
		depth, index, ok := c.move(n, slot)
		if !ok || index < 0 || depth != c.depth || c.dropSlot(slot) != slot {
			reject(n, "private receive requires a live queue slot")
			return n
		}
		ch.owners = ch.owners[1:]
		ch.count--
		c.heap = slices.Delete(c.heap, index, index+1)
		body.Append(dropPointer(n.Pos(), slot, c.guarded[slot]))
	}
	if pair != nil && !ir.IsBlank(pair.Lhs[1]) {
		status := pair.Lhs[1].(*ir.Name)
		c.write(status)
		as := ir.NewAssignStmt(n.Pos(), status, ir.NewBool(n.Pos(), ready))
		if pair.Def {
			as.Def = true
			status.Defn = as
		}
		body.Append(as)
	}
	return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), body))
}

// Lift the unconditional prefix of scalar receives in evaluation order.
// A true result means the remainder of this operand cannot read mutable
// storage, cause a fault, or change control flow. Only then can the next
// receive run ahead of it. Each short-circuit operand starts a new prefix.
func (c *checker) checkCondition(n *ir.IfStmt) {
	if len(c.shared) == 0 {
		c.value(n.Cond)
		return
	}
	type conditional struct {
		operand *ir.Node
		init    ir.Nodes
	}
	var pending []conditional
	var lift func(*ir.Node, *ir.Nodes) bool
	lift = func(arg *ir.Node, init *ir.Nodes) bool {
		if len((*arg).Init()) != 0 {
			return false
		}
		switch v := (*arg).(type) {
		case *ir.LogicalExpr:
			lift(&v.X, init)
			var rhs ir.Nodes
			lift(&v.Y, &rhs)
			if len(rhs) != 0 {
				pending = append(pending, conditional{&v.Y, rhs})
			}
		case *ir.BinaryExpr:
			if !lift(&v.X, init) {
				return false
			}
			return receiveBinary(v.Op()) && scalar(v.Type()) && lift(&v.Y, init)
		case *ir.UnaryExpr:
			if v.Op() == ir.ONOT {
				return lift(&v.X, init)
			}
			if v.Op() != ir.ORECV || !c.shared[v.X] || !scalar(v.Type()) {
				return false
			}
			tmp := typecheck.TempAt(v.Pos(), c.fn, v.Type())
			as := ir.NewAssignStmt(v.Pos(), tmp, v)
			init.Append(c.receiveShared(as, v, ir.Nodes{tmp}, true))
			*arg = tmp
			return true
		default:
			return v.Op() == ir.OLITERAL && scalar(v.Type())
		}
		return false
	}
	lift(&n.Cond, n.PtrInit())
	// optionalPointer proved that the first test reads only the status
	// and that every later operand requires delivery. The opposite edge
	// can still be a closed receive. Let branches restore the owner on
	// just the successful edge.
	p := c.receiveGuards[n].owner
	if p != nil {
		c.live[p] = c.depth
	}
	c.value(n.Cond)
	if p != nil {
		delete(c.live, p)
	}
	// Keep cancellation exits behind the same guard as their receive.
	// Install the generated prelude after checking the user expression,
	// ahead of any guard that tests a received operand.
	for _, p := range pending {
		*p.operand = ir.InitExpr(p.init, *p.operand)
	}
}

// A short declaration may introduce several independent channels.
// With fresh names and constant capacities no operand can observe an
// earlier assignment. Keep the makes in source order and let the usual
// channel checks validate each declaration, including its capacity.
func splitChannelDecls(fn *ir.Func) {
	var body ir.Nodes
	start := 0
	for i, stmt := range fn.Body {
		as, ok := stmt.(*ir.AssignListStmt)
		if !ok || !channelDecls(fn, as) {
			continue
		}
		body = append(body, fn.Body[start:i]...)
		for j, lhs := range as.Lhs {
			x := lhs.(*ir.Name)
			init := ir.NewAssignStmt(x.Pos(), x, as.Rhs[j])
			init.Def, x.Defn = true, init
			init.SetInit(as.Init()[j : j+1 : j+1])
			init.SetTypecheck(1)
			body = append(body, init)
		}
		start = i + 1
	}
	if start != 0 {
		fn.Body = append(body, fn.Body[start:]...)
	}
}

func channelDecls(fn *ir.Func, as *ir.AssignListStmt) bool {
	if as.Op() != ir.OAS2 || !as.Def || len(as.Lhs) < 2 || len(as.Lhs) != len(as.Rhs) || len(as.Init()) != len(as.Lhs) {
		return false
	}
	for i, lhs := range as.Lhs {
		x, ok := lhs.(*ir.Name)
		if !ok || x.Class != ir.PAUTO || x.Curfn != fn || x.Defn != as || x.Addrtaken() || x.IsClosureVar() || !x.Type().IsChan() {
			return false
		}
		d, ok := as.Init()[i].(*ir.Decl)
		if !ok || d.Op() != ir.ODCL || d.X != x {
			return false
		}
		mk, ok := as.Rhs[i].(*ir.MakeExpr)
		if !ok || mk.Op() != ir.OMAKECHAN || !types.Identical(mk.Type(), x.Type()) || mk.Cap != nil || len(mk.Init()) != 0 || mk.Len == nil || len(mk.Len.Init()) != 0 || bound(mk.Len, -1) < 0 {
			return false
		}
	}
	return true
}
