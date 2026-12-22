// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// A captured synchronization variable needs one stable address. A captured
// value protected by that lock has two representations: the local while
// main owns it, and a private cell while workers share it. Neither requires
// a pointer into a stack or a separately allocated closure environment.
type sharedCapture struct {
	local, cell *ir.Name
	sites       []*ir.GoDeferStmt
}

func sharedCaptures(pkg *ir.Package) []*sharedCapture {
	for _, main := range pkg.Funcs {
		if frameMain(main) && concreteBody(main) && entryFrame(main) {
			return shareWorkers(pkg, main)
		}
	}
	return nil
}

func shareWorkers(pkg *ir.Package, main *ir.Func) []*sharedCapture {
	workers := make(map[*ir.Func]*ir.GoDeferStmt)
	written := make(map[*ir.Name]bool)
	for _, stmt := range main.Body {
		site, _ := workerLaunch(stmt)
		if site == nil {
			continue
		}
		fn := taskLiteral(site, main)
		if fn == nil {
			continue
		}
		workers[fn] = site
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
				storageWrites(n, func(v *ir.Name) {
					if v.IsClosureVar() {
						written[v.Canonical()] = true
					}
				})
			})
		}
	}
	if len(workers) == 0 || functionReferences(pkg)[main] != 0 {
		return nil
	}
	// All captures of one storage location must participate. A
	// retained closure or a second level of indirection invalidates it.
	sites := make(map[*ir.Name][]*ir.GoDeferStmt)
	var excluded ir.NameSet
	for _, fn := range pkg.Funcs {
		for _, v := range fn.ClosureVars {
			x := v.Canonical()
			if x.Curfn != main {
				continue
			}
			if workers[fn] == nil || v.Outer != x || v.Curfn != fn || v.Addrtaken() && !mutexType(x.Type()) && !atomicType(x.Type()) {
				excluded.Add(x)
			}
			sites[x] = append(sites[x], workers[fn])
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
		} else if !written[x] || x.Addrtaken() || !(scalar(x.Type()) || x.Type().IsStruct() && packageField(x.Type())) {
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
			shared = append(shared, c)
		}
	}
	if len(cells) == 0 {
		return nil
	}
	for _, fn := range pkg.Funcs {
		if fn != main && workers[fn] == nil {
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
	joins := tasks.channelJoins(main)
	var captured ir.NameSet
	for _, fn := range pkg.Funcs {
		for _, v := range fn.ClosureVars {
			if v.Type().IsChan() {
				captured.Add(v.Canonical())
			}
		}
	}
	joins = make(channelFlows).signalJoins(main, joins, true, captured)
	start := make(map[*ir.GoDeferStmt]int)
	for i, stmt := range main.Body {
		if site, _ := workerLaunch(stmt); site != nil {
			start[site] = i
		}
	}
	edges := make([]ir.Nodes, len(main.Body)+1)
	for _, c := range shares {
		// Each overlapping set of workers has one shared interval.
		// After its last join the parent can use the local again,
		// including before another launch using the same storage.
		slices.SortFunc(c.sites, func(x, y *ir.GoDeferStmt) int { return start[x] - start[y] })
		for sites := c.sites; len(sites) > 0; {
			first := start[sites[0]]
			last := first
			s := &ir.OwnershipShare{Local: c.local, Cell: c.cell}
			for len(sites) > 0 && start[sites[0]] <= last {
				site := sites[0]
				sites = sites[1:]
				at, found := start[site]
				end, ok := joins[site]
				if !found || !ok || end.waiter != nil || end.at <= at || pkg.OwnershipGuards[c.cell] == nil {
					reject(site, "shared capture requires a common mutex and a complete join in main")
					return
				}
				worker := ir.OwnershipJoin{Launch: site}
				if loop, ok := main.Body[at].(*ir.RangeStmt); ok {
					worker.LaunchTrips = loop.X
				}
				wait := main.Body[end.at]
				if loop, ok := wait.(*ir.RangeStmt); ok && len(loop.Body) == 1 {
					worker.DrainTrips = loop.X
					wait = loop.Body[0]
				}
				recv, ok := wait.(*ir.UnaryExpr)
				if !ok || recv.Op() != ir.ORECV || recv.X.Op() != ir.ONAME {
					reject(site, "missing shared worker completion receive")
					return
				}
				worker.Drain, worker.Channel = recv, recv.X.(*ir.Name)
				s.Workers = append(s.Workers, worker)
				last = max(last, end.at)
			}
			if !isolateShare(main, s, first, last, edges) {
				return
			}
			pkg.OwnershipShares = append(pkg.OwnershipShares, s)
		}
	}
	var body ir.Nodes
	for i, stmt := range main.Body {
		body = append(body, edges[i]...)
		body = append(body, stmt)
	}
	main.Body = append(body, edges[len(main.Body)]...)
}

// Neither representation has an alias. Exclude all parent uses,
// including hidden operands, from the interval owned by workers.
func isolateShare(main *ir.Func, s *ir.OwnershipShare, first, last int, edges []ir.Nodes) bool {
	var exposed func(ir.Node) bool
	exposed = func(n ir.Node) bool { return n == s.Local || ir.DoChildrenWithHidden(n, exposed) }
	for _, stmt := range main.Body[first : last+1] {
		if exposed(stmt) {
			reject(stmt, "parent access before all shared workers have joined")
			return false
		}
	}
	s.Publish = ir.NewAssignStmt(main.Body[first].Pos(), s.Cell, s.Local)
	s.Acquire = ir.NewAssignStmt(main.Body[last].Pos(), s.Local, s.Cell)
	edges[first] = append(edges[first], typecheck.Stmt(s.Publish))
	edges[last+1] = append(edges[last+1], typecheck.Stmt(s.Acquire))
	return true
}

// Keep the identity of every ordering event, even when a loop or
// receive expands to blocks with cancellation and cleanup edges.
func bindShareEvent(source, call ir.Node) {
	for _, s := range typecheck.Target.OwnershipShares {
		for i := range s.Workers {
			w := &s.Workers[i]
			if w.Launch == source {
				w.Launch = call
			}
			if w.Drain == source {
				w.Drain = call
			}
		}
	}
}

// Verify the actual calls and their order on the successful path.
// Cancellation exits before a receive can restore a local value.
func shareOrder(fn *ir.Func, s *ir.OwnershipShare, first, last int) bool {
	if len(s.Workers) == 0 {
		return false
	}
	type event struct {
		at    int
		trips ir.Node
	}
	events := make(map[ir.Node]event)
	for _, w := range s.Workers {
		launch, ok := w.Launch.(*ir.CallExpr)
		if !ok || !plainRuntimeCall(launch, "ownershipSpawn", 3) {
			return false
		}
		drain, ok := w.Drain.(*ir.CallExpr)
		if !ok || !plainRuntimeCall(drain, "ownershipExchange", 3) ||
			!ir.IsConst(drain.Args[2], constant.Bool) || ir.BoolVal(drain.Args[2]) ||
			w.Channel == nil || frameChannel(fn, drain.Args[0]) != w.Channel {
			return false
		}
		events[launch], events[drain] = event{-1, w.LaunchTrips}, event{-1, w.DrainTrips}
	}
	for i, stmt := range fn.Body {
		// A conditional receive or a changed range would no longer
		// account for all producers. Keep cancellation exits outside
		// the path to the event and inspect hidden operands as well.
		var trips ir.Node
		var conditional int
		var visit func(ir.Node) bool
		visit = func(n ir.Node) bool {
			if i > first && i < last && n == s.Local || n.Op() == ir.OGOTO {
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
	for _, w := range s.Workers {
		start, end := events[w.Launch].at, events[w.Drain].at
		if start <= first || end <= start || end >= last {
			return false
		}
	}
	return true
}

// Account for exactly two plain accesses in main. A changed operand,
// moved acquire, missing guard or extra reference fails the fixed audit.
func (a *mutexAudit) transfers(fn *ir.Func, shares []*ir.OwnershipShare) {
	for _, s := range shares {
		cell := s.Cell
		p, q := s.Publish, s.Acquire
		first, last := slices.Index(fn.Body, ir.Node(p)), slices.Index(fn.Body, ir.Node(q))
		if a.guards[cell] == nil || first < 0 || last <= first || s.Local.Curfn != fn || s.Local.Addrtaken() ||
			p.Def || q.Def || len(p.Init()) != 0 || len(q.Init()) != 0 ||
			p.X != cell || p.Y != s.Local || q.X != s.Local || q.Y != cell || !shareOrder(fn, s, first, last) {
			a.fail(cell, "cannot verify shared worker transfers")
			return
		}
		a.uses[cell] -= 2
	}
}

// Use the same distinction between definition and reassignment as
// liftWorker. A fresh range key has a definition on every iteration.
func workerInputs(main *ir.Func) ir.NameSet {
	var inputs ir.NameSet
	var writes *ir.ReassignOracle
	for _, stmt := range main.Body {
		site, loop := workerLaunch(stmt)
		if site == nil {
			continue
		}
		task := taskLiteral(site, main)
		if task == nil {
			continue
		}
		if writes == nil {
			writes = new(ir.ReassignOracle)
			writes.Init(main)
		}
		for _, v := range task.ClosureVars {
			x := workerSource(task, v, loop, nil)
			if x == nil || writes.Reassigned(x) {
				continue
			}
			inputs.Add(v)
		}
	}
	return inputs
}
