// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Reconstruct invocation counts from the dispatch graph, independently
// of the closure walk. Every descendant needs a known count and
// a unique launch path. A reusable slot cannot
// establish a unique originating launch.
func (w *workerPlan) writerOrigins() workerRoots {
	origins := make(workerRoots)
	add := func(fn *ir.Func, origin workerOrigin) {
		if _, seen := origins[fn]; seen {
			origin = workerOrigin{}
		}
		origins[fn] = origin
	}
	for _, site := range w.sites {
		if site.target == nil || site.target.Func == nil {
			return nil
		}
		var origin workerOrigin
		if site.dynamic == nil && site.batch == nil && !site.group && site.count > 0 && site.count <= maxTasks {
			origin = workerOrigin{site.stmt, site.count}
		}
		add(site.target.Func, origin)
	}
	// A parent has a strictly greater descendant count than its children.
	for _, fn := range slices.Backward(childOrder(w.children)) {
		plan := w.children[fn]
		if plan.indices != nil && len(plan.indices) != len(plan.sites) {
			return nil
		}
		for i, edge := range plan.sites {
			if edge.target == nil || edge.target.Func == nil || w.children[edge.target.Func].count >= plan.count {
				return nil
			}
			origin := origins[fn]
			n := plan.index(i).repeat
			if plan.stream || !plan.signal || origin.root == nil || n < 1 || n > maxTasks/origin.repeat {
				origin = workerOrigin{}
			} else {
				origin.repeat *= n
			}
			add(edge.target.Func, origin)
		}
	}
	return origins
}

// Replay the writer budget against the scheduler's actual dispatch
// table. Neither a reserved upper bound nor a reused slot is an exact
// execution count.
func (w *workerPlan) validSequenceLaunches(sequences []*ir.OwnershipSequence) bool {
	if len(sequences) == 0 {
		return true
	}
	origins := w.writerOrigins()
	for _, seq := range sequences {
		if !seq.Local.Type().IsArray() || seq.Cell == nil || seq.Local.Type() != seq.Cell.Type() || len(seq.Writers) == 0 {
			return false
		}
		left := seq.Local.Type().NumElem()
		seen := make(map[*ir.Func]bool)
		for _, writer := range seq.Writers {
			if seen[writer.Func] || writer.Func == nil || writer.Launch == nil {
				return false
			}
			seen[writer.Func] = true
			if writer.Trips <= 0 || writer.PerCall <= 0 || writer.PerCall > int64(len(writer.Stores)) || writer.Trips > left/writer.PerCall {
				return false
			}
			left -= writer.Trips * writer.PerCall
			if origins[writer.Func] != (workerOrigin{writer.Launch, writer.Trips}) {
				return false
			}
		}
		if left != 0 {
			return false
		}
	}
	return true
}

// The counter starts in private zeroed storage. Only an immediate unit
// increment may follow a store. Account for every use, including hidden
// operands. The ordinary lock audit covers both accesses and checks the
// payload independently. Consequently the kth store writes slot k.
func (a *mutexAudit) checkSequenceWrites(fn *ir.Func) {
	a.stores = nil
	pkg := typecheck.Target
	if pkg == nil || pkg.PackageOwnership == nil {
		return
	}
	for _, seq := range pkg.OwnershipSequences {
		if seq.Cell == nil || !sharedStorage(seq.Cell) || seq.Cell.Type() != seq.Local.Type() ||
			seq.Count.Defn != nil || seq.Count.Type() != types.Types[types.TINT] || !guardableValue(seq.Count) {
			a.fail(seq.Count, "invalid shared sequence storage")
			return
		}
		uses := 0
		anyWithHidden(fn, func(n ir.Node) bool {
			if n == seq.Count {
				uses++
			}
			return false
		})
		if a.fixed && frameMain(fn) && seq.Snapshot != nil {
			// The length and every payload slot form one publication.
			// Independent locks on disjoint fields cannot protect this pair.
			count := a.guards[seq.Count]
			if !seqSnapshot(fn, seq, pkg.OwnershipShares) || len(count) != 1 ||
				!guardedRegion(a.guards[seq.Cell], count[0].Lock, whole(seq.Cell)) {
				a.fail(fn, "cannot verify shared sequence length acquisition")
				return
			}
			a.uses[seq.Count]--
			uses--
		}
		for _, writer := range seq.Writers {
			if writer.Func != fn {
				continue
			}
			if !a.sequenceWriter(fn, seq, writer) {
				a.fail(fn, "cannot verify shared sequence writer")
				return
			}
			uses -= 2 * len(writer.Stores)
		}
		if uses != 0 {
			a.fail(fn, "unaccounted shared sequence counter access")
			return
		}
	}
}

// Replay each branch from its incoming publication index. Every
// physical store must occur once in the IR, while the index after each
// join is exact unless main acquires the actual count. The mutex audit
// separately checks both arms, including code after the last store.
func (a *mutexAudit) sequenceWriter(fn *ir.Func, seq *ir.OwnershipSequence, w ir.OwnershipWriter) bool {
	if w.PerCall <= 0 || len(w.Stores) == 0 || anyWithHidden(fn, func(n ir.Node) bool { return n.Op() == ir.OGOTO }) {
		return false
	}
	stores := w.Stores
	var replay func(ir.Nodes, int, int64) int64
	replay = func(body ir.Nodes, entry int, next int64) int64 {
		depth := entry
		for i := 0; i < len(body); i++ {
			if len(stores) == 0 {
				// The worker epilogue can include generated completion calls.
				return next
			}
			stmt := body[i]
			switch _, op := mutexCall(stmt); op {
			case "Lock":
				depth++
				continue
			case "Unlock":
				depth--
				if depth < entry {
					return -1
				}
				continue
			}
			if depth == 0 && sequenceInput(fn, stmt) {
				continue
			}
			switch v := stmt.(type) {
			case *ir.IfStmt:
				if depth == 0 || len(v.Init()) != 0 {
					return -1
				}
				end := replay(v.Body, depth, next)
				other := replay(v.Else, depth, next)
				if end < 0 || other < 0 || end != other && seq.Snapshot == nil {
					return -1
				}
				next = max(end, other)
				continue
			case *ir.BlockStmt:
				if len(v.Init()) != 0 {
					return -1
				}
				next = replay(v.List, depth, next)
				if next < 0 {
					return -1
				}
				continue
			}
			if depth == 0 || stmt.Op() != ir.OAS && stmt.Op() != ir.OASOP {
				return -1
			}
			if stmt != stores[0] {
				continue
			}
			as := stores[0]
			at, ok := as.X.(*ir.IndexExpr)
			if !ok || at.Op() != ir.OINDEX || at.X != seq.Cell || at.Index != seq.Count || at.RType != nil ||
				len(at.Init()) != 0 || as.Def || len(as.Init()) != 0 || i+1 >= len(body) || a.fixed && !at.Bounded() {
				return -1
			}
			i++
			add, ok := body[i].(*ir.AssignOpStmt)
			if !ok || add.X != seq.Count || add.AsOp != ir.OADD || len(add.Init()) != 0 || !integerLiteral(add.Y, 1) {
				return -1
			}
			if a.stores == nil {
				a.stores = make(map[*ir.IndexExpr]*ir.OwnershipSequence)
			}
			if a.stores[at] != nil {
				return -1
			}
			a.stores[at] = seq
			stores = stores[1:]
			next++
		}
		if depth != entry && len(stores) != 0 {
			return -1
		}
		return next
	}
	return replay(fn.Body, 0, 0) == w.PerCall && len(stores) == 0
}

// The length is private to the parent and defined once, immediately
// after the matching data acquisition. The transfer audit independently
// checks that every writer has joined before that acquisition.
func seqSnapshot(fn *ir.Func, seq *ir.OwnershipSequence, shares []*ir.OwnershipShare) bool {
	read := seq.Snapshot
	length, ok := read.X.(*ir.Name)
	if !ok || length.Class != ir.PAUTO || length.Curfn != fn || length.Addrtaken() || length.IsClosureVar() || length.Type() != seq.Count.Type() || read.Y != seq.Count || !read.Def || length.Defn != read || !recordDecl(read, length) {
		return false
	}
	var prev ir.Node
	seen := false
	for _, stmt := range fn.Body {
		if stmt == read {
			if seen {
				return false
			}
			for _, s := range shares {
				if s.Cell == seq.Cell && s.Local == seq.Local && prev == s.Acquire {
					seen = true
					break
				}
			}
			if !seen {
				return false
			}
		} else if anyWithHidden(stmt, func(n ir.Node) bool {
			if !seen && n == length || n == read {
				return true
			}
			changed := false
			storageTargets(n, func(dst ir.Node) {
				if dst == length {
					changed = true
				}
			})
			return changed
		}) {
			return false
		}
		prev = stmt
	}
	return seen
}
