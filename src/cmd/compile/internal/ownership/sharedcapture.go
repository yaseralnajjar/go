// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A captured synchronization variable needs one stable address. A captured
// value protected by that lock has two representations: the local while
// main owns it, and a private cell while workers share it. Neither requires
// a pointer into a stack or a separately allocated closure environment.
type sharedCapture struct {
	local, cell *ir.Name
	sites       []*ir.GoDeferStmt
}

func (tasks *taskChecks) sharedCaptures(pkg *ir.Package) []*sharedCapture {
	for _, main := range pkg.Funcs {
		if frameMain(main) && concreteBody(main) && entryFrame(main) {
			shared := tasks.shareWorkers(pkg, main)
			for _, c := range shared {
				delete(tasks.versionWrites, c.local)
			}
			for x := range tasks.versionWrites {
				reject(x, "atomic snapshot replacement requires a shared binding with a checked lifetime")
			}
			return shared
		}
	}
	return nil
}

// A registered child shares the publication interval of its root in
// main. Only follow private registrations. An arbitrary nested closure
// can outlive the group, even when its parent is a registered task.
type workerOrigin struct {
	root   *ir.GoDeferStmt
	repeat int64 // invocations per launch of root
}

type workerRoots map[*ir.Func]workerOrigin

// Visit each registered parent before its children. The guard audit and
// the publication analysis must agree on which launches share a join.
func (tasks *taskChecks) walkWorkers(main *ir.Func, visit func(*ir.Func, *ir.RangeStmt, *ir.RangeStmt, workerOrigin)) bool {
	type scope struct {
		parent *ir.Func
		origin workerOrigin
	}
	var work []scope
	for _, start := range tasks.workerStarts(main.Body) {
		site := start.site
		fn := taskLiteral(site, main)
		if fn == nil {
			continue
		}
		origin := workerOrigin{site, 1}
		visit(fn, start.loop, start.outer, origin)
		if tasks.trees[site] != 0 {
			work = append(work, scope{fn, origin})
		}
	}
	for len(work) > 0 {
		cur := work[0]
		work = work[1:]
		for _, edge := range tasks.registrations[cur.parent] {
			fn := taskLiteral(edge.site, cur.parent)
			if fn == nil || tasks.completion[fn] == nil || edge.limit < 1 || edge.limit > maxTasks/cur.origin.repeat {
				return false
			}
			origin := workerOrigin{cur.origin.root, edge.limit * cur.origin.repeat}
			visit(fn, edge.loop, nil, origin)
			work = append(work, scope{fn, origin})
		}
	}
	return true
}

// Every link to the entry frame must belong to the same launch. The
// canonical object alone says nothing about an intermediate closure.
func (roots workerRoots) captures(fn *ir.Func, v *ir.Name) bool {
	site := roots[fn].root
	if site == nil {
		return false
	}
	x := v.Canonical()
	for v != x {
		if fn == nil || v == nil || !v.IsClosureVar() || v.Curfn != fn || roots[fn].root != site {
			return false
		}
		v, fn = v.Outer, fn.ClosureParent
	}
	return true
}

func (tasks *taskChecks) shareWorkers(pkg *ir.Package, main *ir.Func) []*sharedCapture {
	workers := make(workerRoots)
	var order []*ir.Func
	ok := tasks.walkWorkers(main, func(fn *ir.Func, _, _ *ir.RangeStmt, origin workerOrigin) {
		workers[fn] = origin
		order = append(order, fn)
	})
	if !ok || len(workers) == 0 || functionReferences(pkg)[main] != 0 {
		return nil
	}
	if !tasks.splitSharedRecords(pkg, main, workers) || !tasks.splitSharedBindings(pkg, main, workers) {
		return nil
	}
	written := make(map[*ir.Name]bool)
	for x := range tasks.versionWrites {
		written[x] = true
	}
	var indirect ir.NameSet
	var inputs bool
	for fn := range workers {
		for _, v := range fn.ClosureVars {
			if pointer(v.Type()) && childValue(v.Type().Elem()) {
				inputs = true
				break
			}
		}
		// A captured input still uses the ordinary snapshot path.
		// Only a writer needs to establish shared storage.
		if ir.Any(fn, func(n ir.Node) bool {
			call, ok := n.(*ir.CallExpr)
			if !ok {
				return false
			}
			x, _ := directSyncCall(call)
			return x != nil && mutexType(x.Type())
		}) {
			ir.Visit(fn, func(n ir.Node) {
				storageTargets(n, func(dst ir.Node) {
					root := ir.OuterValue(dst)
					if v, ok := root.(*ir.Name); ok && v.IsClosureVar() {
						written[v.Canonical()] = true
					} else if p := sharedProjection(root); p != nil {
						// A worker may write through its own reborrow of a capture.
						indirect.Add(p.Canonical())
					}
				})
			})
		}
	}
	ir.WithFunc(main, func() { tasks.lowerSharedSequences(pkg, main, workers, written) })
	tasks.normalizeSharedVersions(pkg, main, workers, written)
	if inputs || len(indirect) != 0 {
		normalizeSharedOwners(pkg, main, workers, order, indirect, written)
	}
	if len(tasks.virtual) != 0 {
		for _, fn := range pkg.Funcs {
			if ir.Any(fn, func(n ir.Node) bool {
				x, ok := n.(*ir.Name)
				return ok && tasks.virtual.Has(x.Canonical())
			}) {
				reject(fn, "conditional shared borrow requires a proven, unobservable address on every path")
				return nil
			}
		}
	}
	// All captures of one storage location must participate. A
	// retained closure outside the registered tree invalidates it.
	sites := make(map[*ir.Name][]*ir.GoDeferStmt)
	var excluded ir.NameSet
	for _, fn := range pkg.Funcs {
		for _, v := range fn.ClosureVars {
			x := v.Canonical()
			if x.Curfn != main {
				continue
			}
			if !workers.captures(fn, v) || v.Addrtaken() && !mutexType(x.Type()) && !atomicType(x.Type()) {
				excluded.Add(x)
			}
			sites[x] = append(sites[x], workers[fn].root)
		}
	}
	// A declaration in a loop could need a different identity each
	// iteration. Limit promotion to unconditional entry-frame locals.
	var shared []*sharedCapture
	cells := make(map[*ir.Name]*sharedCapture)
	for i, stmt := range main.Body {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || len(as.Init()) != 1 {
			continue
		}
		x, ok := as.X.(*ir.Name)
		if !ok || x.Class != ir.PAUTO || x.Curfn != main || x.AutoTemp() || x.IsClosureVar() || len(sites[x]) == 0 || excluded.Has(x) {
			continue
		}
		d, ok := as.Init()[0].(*ir.Decl)
		if !ok || d.X != x || d.Op() != ir.ODCL || len(d.Init()) != 0 {
			continue
		}
		sync := mutexType(x.Type()) || atomicType(x.Type())
		if sync {
			if as.Y != nil {
				continue
			}
		} else if !written[x] || x.Addrtaken() || !sharedField(x.Type()) {
			continue
		}
		c := &sharedCapture{local: x, sites: sites[x]}
		cell := ir.NewNameAt(x.Pos(), typecheck.LookupNum("ownership.shared", len(pkg.Externs)), x.Type())
		cell.Class = ir.PEXTERN
		cell.SetAddrtaken(sync)
		pkg.Externs = append(pkg.Externs, cell)
		c.cell = cell
		cells[x] = c
		if sync {
			// The BSS cell is already zero and main runs exactly once.
			main.Body[i] = typecheck.Stmt(ir.NewBlockStmt(as.Pos(), nil))
		} else {
			if !scalar(x.Type()) {
				pkg.OwnershipSharedStorage.Add(cell)
			}
			if x.Type().IsArray() {
				for _, seq := range pkg.OwnershipSequences {
					if seq.Local == x {
						seq.Cell = cell
					}
				}
			}
			shared = append(shared, c)
		}
	}
	if len(cells) == 0 {
		return nil
	}
	for _, fn := range pkg.Funcs {
		if fn != main && workers[fn].root == nil {
			continue
		}
		var edit func(ir.Node) ir.Node
		edit = func(n ir.Node) ir.Node {
			if v, ok := n.(*ir.Name); ok {
				if c := cells[v.Canonical()]; c != nil && (fn != main || c.cell.Addrtaken()) {
					return c.cell
				}
				return n
			}
			ir.EditChildrenWithHidden(n, edit)
			return n
		}
		ir.EditChildrenWithHidden(fn, edit)
		fn.ClosureVars = slices.DeleteFunc(fn.ClosureVars, func(v *ir.Name) bool { return cells[v.Canonical()] != nil })
	}
	main.Dcl = slices.DeleteFunc(main.Dcl, func(x *ir.Name) bool { return cells[x] != nil && cells[x].cell.Addrtaken() })
	// Publication lowering has turned slices into arrays with a known
	// length. Revisit their index uses after removing closure aliases.
	if len(pkg.OwnershipSequences) != 0 {
		var arrays ir.NameSet
		for _, seq := range pkg.OwnershipSequences {
			arrays.Add(seq.Local)
		}
		points := make(map[*ir.IndexExpr]*flowPoint)
		ir.VisitList(main.Body, func(n ir.Node) {
			if at, ok := n.(*ir.IndexExpr); ok && at.Op() == ir.OINDEX && len(at.Init()) == 0 && at.RType == nil {
				x, ok := at.X.(*ir.Name)
				if ok && arrays.Has(x) && indexOperand(at.Index, x.Type().NumElem()) != nil {
					points[at] = nil
				}
			}
		})
		if len(points) != 0 {
			boundLocalIndices(main, points, nil)
		}
	}
	return shared
}

// transferShares runs after lifting so both kinds of join can inspect
// the actual channel arguments. A delegated wait only orders its waiter.
// Do not let it restore the parent's exclusive access.
func (tasks *taskChecks) transferShares(pkg *ir.Package, shares []*sharedCapture) {
	main := shares[0].local.Curfn
	if ir.Any(main, func(n ir.Node) bool { return n.Op() == ir.OGOTO }) {
		reject(main, "cannot jump across shared worker lifetimes")
		return
	}
	joins, failure := tasks.proveChannelJoins(main)
	if failure != nil {
		failure.report()
		return
	}
	var captured ir.NameSet
	for _, fn := range pkg.Funcs {
		for _, v := range fn.ClosureVars {
			if v.Type().IsChan() {
				captured.Add(v.Canonical())
			}
		}
	}
	joins = make(channelFlows).signalJoins(main, joins, true, captured, nil)
	start := make(map[*ir.GoDeferStmt]int)
	ranges := make(map[*ir.GoDeferStmt]*ir.RangeStmt)
	ordinal := make(map[*ir.GoDeferStmt]int)
	for i, w := range tasks.workerStarts(main.Body) {
		start[w.site] = i
		ranges[w.site] = w.loop
		ordinal[w.site] = len(ordinal)
	}
	edges := make([]ir.Nodes, len(main.Body)+1)
	for _, c := range shares {
		// Each overlapping set of workers has one shared interval.
		// After its last join the parent can use the local again,
		// including before another launch using the same storage.
		slices.SortFunc(c.sites, func(x, y *ir.GoDeferStmt) int { return ordinal[x] - ordinal[y] })
		// All siblings share a single publication and join interval.
		for sites := slices.Compact(c.sites); len(sites) > 0; {
			first := start[sites[0]]
			last := first
			s := &ir.OwnershipShare{Local: c.local, Cell: c.cell}
			loop, _ := main.Body[first].(*ir.RangeStmt)
			_, repeated := tasks.cycles[loop]
			entry := joins[sites[0]]
			cycle, begin := entry.phase, entry.first
			if repeated {
				if cycle == nil || len(cycle.active) == 0 {
					reject(sites[0], "shared workers must join on every iteration")
					return
				}
				if begin < 0 || begin+len(cycle.active) >= len(loop.Body) || loop.Body[begin+len(cycle.active)] != cycle.wait {
					reject(sites[0], "missing shared worker phase")
					return
				}
			}
			groups := make(map[int]int)
			for len(sites) > 0 && start[sites[0]] <= last && (!repeated || joins[sites[0]].phase == cycle) {
				site := sites[0]
				sites = sites[1:]
				at, found := start[site]
				end, ok := joins[site]
				if !found || !ok || end.waiter != nil || pkg.OwnershipGuards[c.cell] == nil {
					reject(site, "shared capture requires a common mutex and a complete join in main")
					return
				}
				body := main.Body
				if repeated {
					// Each complete phase ends its own worker loans.
					// Interpret both endpoints in its body, before
					// installing transfers for any of its captures.
					if end.cycle != loop || end.at != first || len(end.earlier) != 0 || tasks.launches[site] != cycle.done {
						reject(site, "shared workers must join on every iteration")
						return
					}
					s.Loop = loop
					body, at = loop.Body, begin
					end.at = at + len(cycle.active)
				} else if end.at <= at {
					reject(site, "shared capture requires a join after launch")
					return
				} else {
					last = max(last, end.at)
				}
				j, exists := groups[end.at]
				if !exists {
					group, ok := sharedJoin(body, end)
					if !ok {
						reject(site, "missing shared worker completion receive")
						return
					}
					j = len(s.Joins)
					groups[end.at] = j
					s.Joins = append(s.Joins, group)
				}
				launch := ir.OwnershipEvent{Op: site}
				if loop := ranges[site]; loop != nil {
					launch.Trips = loop.X
				}
				s.Joins[j].Launches = append(s.Joins[j].Launches, launch)
			}
			interval := main.Body[first : last+1]
			if repeated {
				interval = loop.Body[begin : begin+len(cycle.active)+1]
			}
			bindShare(interval, s)
			pkg.OwnershipShares = append(pkg.OwnershipShares, s)
			if repeated {
				cycle.shares = append(cycle.shares, s)
				continue
			}
			edges[first] = append(edges[first], s.Publish)
			edges[last+1] = append(edges[last+1], s.Acquire)
			for _, seq := range pkg.OwnershipSequences {
				if seq.Local == s.Local && seq.Snapshot != nil {
					edges[last+1] = append(edges[last+1], typecheck.Stmt(seq.Snapshot))
				}
			}
		}
	}
	for loop, schedule := range tasks.cycles {
		for _, phase := range schedule {
			if len(phase.shares) > 0 {
				schedule.install(loop)
				break
			}
		}
	}
	var body ir.Nodes
	for i, stmt := range main.Body {
		body = append(body, edges[i]...)
		body = append(body, stmt)
	}
	main.Body = append(body, edges[len(main.Body)]...)
}

// Between publication and the last join the parent is another
// participant. Redirect its accesses to the same guarded cell. The
// fixed mutex audit counts every such use, including hidden operands.
// Only the publish and acquire themselves have an unguarded exemption.
func bindShare(interval ir.Nodes, s *ir.OwnershipShare) {
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if n == s.Local {
			return s.Cell
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	for _, stmt := range interval {
		ir.EditChildrenWithHidden(stmt, edit)
	}
	s.Publish = typecheck.Stmt(ir.NewAssignStmt(interval[0].Pos(), s.Cell, s.Local)).(*ir.AssignStmt)
	s.Acquire = typecheck.Stmt(ir.NewAssignStmt(interval[len(interval)-1].Pos(), s.Local, s.Cell)).(*ir.AssignStmt)
}

// Preserve each distinct receive. Observing only the last one cannot
// exclude a missing wait when several workers share a signal channel.
func sharedJoin(body ir.Nodes, end joinPoint) (ir.OwnershipJoin, bool) {
	var group ir.OwnershipJoin
	for i := 0; i <= len(end.earlier); i++ {
		at := end.at
		if i < len(end.earlier) {
			at = end.earlier[i]
		}
		wait := ir.OwnershipEvent{Op: body[at]}
		source := wait.Op
		if end.result != nil {
			// Only a proven task drain can use a value receive as a
			// completion signal. Keep the assignment for bindShareEvent
			// and check the generated exchange again in shareOrder.
			loop, ok := wait.Op.(*ir.RangeStmt)
			if !ok || len(end.earlier) != 0 || len(loop.Body) == 0 || loop.Body[0] != end.result {
				return ir.OwnershipJoin{}, false
			}
			wait.Trips, wait.Op = loop.X, end.result
			source = end.result.Y
		} else if loop, ok := wait.Op.(*ir.RangeStmt); ok && len(loop.Body) == 1 {
			wait.Trips, wait.Op = loop.X, loop.Body[0]
			source = wait.Op
		}
		recv, ok := source.(*ir.UnaryExpr)
		if !ok || recv.Op() != ir.ORECV || recv.X.Op() != ir.ONAME || group.Channel != nil && recv.X != group.Channel {
			return ir.OwnershipJoin{}, false
		}
		group.Channel = recv.X.(*ir.Name)
		group.Receives = append(group.Receives, wait)
	}
	return group, true
}

// Keep the identity of every ordering event, even when a loop or
// receive expands to blocks with cancellation and cleanup edges.
func bindShareEvent(source, call ir.Node) {
	for _, s := range typecheck.Target.OwnershipShares {
		for _, group := range s.Joins {
			for _, set := range [][]ir.OwnershipEvent{group.Launches, group.Receives} {
				for i, e := range set {
					if e.Op == source {
						set[i].Op = call
					}
				}
			}
		}
	}
}

// A result carries the completion signal in the same exchange as the
// value. A wide indexed result moves an owned record. The pointer
// transfer audit checks its drop slot and the cancellation edge.
func joinReceive(fn *ir.Func, call *ir.CallExpr, ch *ir.Name) bool {
	if !frameMain(fn) || !ch.Type().IsChan() || !ch.Type().ChanDir().CanRecv() {
		return false
	}
	elem := ch.Type().Elem()
	switch {
	case wordValue(elem):
		if !plainRuntimeCall(call, "ownershipExchange", 3) {
			return false
		}
	case pointer(elem):
		if !plainRuntimeCall(call, "ownershipExchangePointer", 3) || !ir.IsNil(call.Args[1]) || !types.Identical(call.Args[1].Type(), elem) {
			return false
		}
	default:
		return false
	}
	return ir.IsConst(call.Args[2], constant.Bool) && !ir.BoolVal(call.Args[2]) && schedulerChannel(fn, call.Args[0]) == ch
}

// Verify the actual calls and their order on the successful path.
// Cancellation exits before a receive can restore a local value.
func shareOrder(fn *ir.Func, s *ir.OwnershipShare, body ir.Nodes, first, last int) bool {
	if len(s.Joins) == 0 {
		return false
	}
	type event struct {
		at    int
		trips ir.Node
	}
	events := make(map[ir.Node]event)
	for _, group := range s.Joins {
		if group.Channel == nil || len(group.Launches) == 0 || len(group.Receives) == 0 {
			return false
		}
		for _, launch := range group.Launches {
			call, ok := launch.Op.(*ir.CallExpr)
			if !ok || !plainRuntimeCall(call, "ownershipSpawn", 3) || events[call].at != 0 {
				return false
			}
			events[call] = event{-1, launch.Trips}
		}
		for _, recv := range group.Receives {
			call, ok := recv.Op.(*ir.CallExpr)
			if !ok || !joinReceive(fn, call, group.Channel) || events[call].at != 0 {
				return false
			}
			events[call] = event{-1, recv.Trips}
		}
	}
	if s.Loop != nil {
		// Scheduler lowering can wrap the loop in a block. Require
		// exactly one unconditional occurrence and exclude copies of
		// the ordering events elsewhere, including the range header.
		found, nested := false, false
		var outside func(ir.Node) bool
		outside = func(n ir.Node) bool {
			if n == s.Loop {
				if found || nested {
					return true
				}
				found = true
				header := *s.Loop
				header.Body = nil
				return ir.DoChildrenWithHidden(&header, outside)
			}
			if _, ok := events[n]; ok || n.Op() == ir.OGOTO {
				return true
			}
			old := nested
			nested = nested || n.Op() != ir.OBLOCK
			bad := ir.DoChildrenWithHidden(n, outside)
			nested = old
			return bad
		}
		if ir.DoChildrenWithHidden(fn, outside) || !found {
			return false
		}
	}
	for i, stmt := range body {
		// A conditional receive or a changed range would no longer
		// account for all producers. Keep cancellation exits outside
		// the path to the event and inspect hidden operands as well.
		var trips ir.Node
		var conditional int
		var visit func(ir.Node) bool
		visit = func(n ir.Node) bool {
			if n.Op() == ir.OGOTO || i > first && i < last && (n == s.Local || n.Op() == ir.OBREAK || n.Op() == ir.OCONTINUE) {
				return true
			}
			if e, ok := events[n]; ok {
				if e.at >= 0 || conditional != 0 || e.trips != trips {
					return true
				}
				e.at = i
				events[n] = e
			}
			switch n.Op() {
			case ir.ORANGE:
				if trips != nil {
					break
				}
				trips = n.(*ir.RangeStmt).X
				bad := ir.DoChildrenWithHidden(n, visit)
				trips = nil
				return bad
			case ir.OIF, ir.OFOR, ir.OSELECT, ir.OSWITCH, ir.OANDAND, ir.OOROR:
			default:
				return ir.DoChildrenWithHidden(n, visit)
			}
			conditional++
			bad := ir.DoChildrenWithHidden(n, visit)
			conditional--
			return bad
		}
		if visit(stmt) {
			return false
		}
	}
	for _, group := range s.Joins {
		// All participants must start before the first drain. A receive
		// from another participant cannot stand in for a missing signal.
		latest := first
		for _, launch := range group.Launches {
			at := events[launch.Op].at
			if at <= first {
				return false
			}
			latest = max(latest, at)
		}
		for _, recv := range group.Receives {
			at := events[recv.Op].at
			if at <= latest || at >= last {
				return false
			}
			latest = at
		}
	}
	return true
}

// A slice argument cannot keep the address of a stack array beyond
// a synchronous call with pointer-free results. The ordinary call
// checks still verify the callee, the bounds and overlapping arguments.
func arrayArgument(base, expr, use, outer ir.Node) bool {
	s, ok := expr.(*ir.SliceExpr)
	if !ok || s.X != base || s.Op() != ir.OSLICEARR && s.Op() != ir.OSLICE3ARR || len(s.Init()) != 0 {
		return false
	}
	call, ok := use.(*ir.CallExpr)
	return ok && localBorrowCall(s, call, outer) && frameBorrowArg(call, s) && plainResults(call.Fun.Type())
}

// Recheck every address use on the lowered body. An address passed
// anywhere else could still be live when the cell changes hands.
func privateArray(x *ir.Name) bool {
	if !x.Type().IsArray() || x.Curfn == nil {
		return false
	}
	found := false
	var w nodeWalk
	w.visit = func(n ir.Node) bool {
		if addr, ok := n.(*ir.AddrExpr); ok && ir.OuterValue(addr.X) == x {
			found = true
			return addr.X != x || addr.Op() != ir.OADDR || len(addr.Init()) != 0 || !arrayArgument(addr, w.parent, w.grand, w.outer)
		}
		return w.children(n)
	}
	return !w.children(x.Curfn) && found
}

// sharedCopy recognizes whole-cell transfers that never cross the
// argument ABI. The private side must have no aliases. The mutex audit
// accounts for every byte of the shared side, including a reset to zero.
func sharedCopy(as *ir.AssignStmt) (cell *ir.Name, write bool) {
	dst, ok := as.X.(*ir.Name)
	if !ok || as.Y == nil || as.Y.Type() == nil || dst.Type() != as.Y.Type() {
		return nil, false
	}
	t := dst.Type()
	if !t.IsArray() && !t.IsStruct() || !sharedField(t) {
		return nil, false
	}
	private := func(x *ir.Name) bool {
		return x.Class == ir.PAUTO && !x.IsClosureVar() && (!x.Addrtaken() || privateArray(x))
	}
	if src, ok := as.Y.(*ir.Name); ok {
		if sharedStorage(src) && private(dst) {
			return src, false
		}
		if sharedStorage(dst) && private(src) {
			return dst, true
		}
	} else if lit, ok := as.Y.(*ir.CompLitExpr); ok && sharedStorage(dst) &&
		(lit.Op() == ir.OARRAYLIT || lit.Op() == ir.OSTRUCTLIT) && len(lit.Init()) == 0 &&
		lit.Prealloc == nil && lit.RType == nil && len(lit.List) == 0 {
		return dst, true
	}
	return nil, false
}

// Copies outside a critical section require the original publication
// pair, whose order, guard and operands are rechecked by transfers.
func sharedTransfer(as *ir.AssignStmt) bool {
	t := as.Y.Type()
	if t == nil || !t.IsArray() && !t.IsStruct() || t.Size() <= maxAggregateSize {
		return false
	}
	if _, ok := as.Y.(*ir.Name); ok {
		if cell, _ := sharedCopy(as); cell != nil {
			return true
		}
	}
	for _, s := range typecheck.Target.OwnershipShares {
		if as == s.Publish && as.X == s.Cell && as.Y == s.Local || as == s.Acquire && as.X == s.Local && as.Y == s.Cell {
			return true
		}
	}
	return false
}

// Account for exactly two plain accesses in main. A changed operand,
// moved acquire, missing guard or extra reference fails the fixed audit.
func (a *mutexAudit) transfers(fn *ir.Func, shares []*ir.OwnershipShare) {
	for _, s := range shares {
		cell := s.Cell
		p, q := s.Publish, s.Acquire
		body := fn.Body
		if s.Loop != nil {
			body = s.Loop.Body
		}
		first, last := slices.Index(body, ir.Node(p)), slices.Index(body, ir.Node(q))
		if a.guards[cell] == nil || first < 0 || last <= first || s.Local.Curfn != fn || s.Local.Addrtaken() ||
			p.Def || q.Def || len(p.Init()) != 0 || len(q.Init()) != 0 ||
			p.X != cell || p.Y != s.Local || q.X != s.Local || q.Y != cell || !shareOrder(fn, s, body, first, last) {
			a.fail(cell, "cannot verify shared worker transfers")
			return
		}
		a.uses[cell] -= 2
	}
}

// Use the same distinction between definition and reassignment as
// liftWorker. A fresh range key has a definition on every iteration.
func (tasks *taskChecks) workerInputs(main *ir.Func) ir.NameSet {
	var inputs ir.NameSet
	var parent *ir.Func
	var writes ir.ReassignOracle
	ok := tasks.walkWorkers(main, func(task *ir.Func, loop, outer *ir.RangeStmt, _ workerOrigin) {
		for _, v := range task.ClosureVars {
			if tasks.forwardedInput(task, v) && inputs.Has(v.Outer) {
				inputs.Add(v)
				continue
			}
			x := workerSource(task, v, loop, outer)
			if x == nil {
				continue
			}
			if parent != task.ClosureParent {
				parent = task.ClosureParent
				writes.Init(parent)
			}
			if !writes.Reassigned(x) {
				inputs.Add(v)
			}
		}
	})
	if !ok {
		return nil
	}
	return inputs
}
