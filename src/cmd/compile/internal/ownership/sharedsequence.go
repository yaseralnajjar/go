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

// A sequence has one publication phase. Each writer extends it by a
// bounded number of elements. A private WaitGroup drain establishes the
// exact length seen by readers, even if workers finish out of order.
// The lock protects both the next index and the element stored there.
type sequencePlan struct {
	root     *ir.Name
	chain    *chain
	elem     *types.Type
	size     int64
	variable bool
	writers  []ir.OwnershipWriter
	values   map[*ir.AssignStmt]ir.Node
}

func (tasks *taskChecks) lowerSharedSequences(pkg *ir.Package, main *ir.Func, workers workerRoots, written map[*ir.Name]bool) {
	for i, stmt := range main.Body {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || as.Y != nil {
			continue
		}
		x := recordLocal(main, as)
		if x == nil || !written[x] || !recordDecl(as, x) {
			continue
		}
		p := sequencePlan{root: x, values: make(map[*ir.AssignStmt]ir.Node)}
		if view(x.Type()) {
			p.elem = x.Type().Elem()
		} else {
			p.chain, p.elem = chainLayout(x)
			if p.chain == nil {
				continue
			}
		}
		if !packageField(p.elem) || !p.collect(pkg, main, i, tasks, workers) {
			continue
		}
		p.lower(pkg, main, as, written)
	}
}

func (p *sequencePlan) collect(pkg *ir.Package, main *ir.Func, decl int, tasks *taskChecks, workers workerRoots) bool {
	roots := make(map[*ir.GoDeferStmt]int64)
	var group *ir.Name
	waited := false
	for i, stmt := range main.Body {
		if i == decl {
			continue
		}
		if group != nil && tasks.waits[stmt] == group {
			waited = true
		}
		site, loop := workerLaunch(stmt)
		if site != nil {
			fn := taskLiteral(site, main)
			if fn != nil && capturesLocal(fn, p.root) {
				done := tasks.launches[site]
				if i < decl || waited || done == nil || group != nil && group != done || tasks.completion[fn] == nil || workers[fn].root != site {
					return false
				}
				group = done
				trips := int64(1)
				if loop != nil {
					if len(loop.Body) != 1 || !loop.X.Type().IsInteger() || tasks.batches[loop] != nil {
						return false
					}
					trips = workerIterations(loop)
				}
				if trips < 1 || trips > maxTasks {
					return false
				}
				roots[site] = trips
			}
		}
		if !anyWithHidden(stmt, func(n ir.Node) bool { return n == p.root }) {
			continue
		}
		if !waited || !p.reader(stmt) {
			return false
		}
	}
	if !waited {
		return false
	}
	for _, fn := range pkg.Funcs {
		if !capturesLocal(fn, p.root) {
			continue
		}
		root := workers[fn].root
		trips := roots[root]
		if trips == 0 || tasks.joinRoot[fn] != nil {
			return false
		}
		for _, v := range fn.ClosureVars {
			if v.Canonical() == p.root && (!workers.captures(fn, v) || v.Addrtaken()) {
				return false
			}
		}
		// Intermediate closures can only forward this capture. A direct
		// reference must be one of the audited stores of a leaf writer.
		if !p.mentions(fn) {
			continue
		}
		if !p.writer(fn, root, trips*workers[fn].repeat) {
			return false
		}
	}
	return len(p.writers) != 0
}

// A helper may suspend before publication. Its result must be a
// private scalar. The caller has no handler or early return
// between successful computation and the guarded store. Cancellation
// exits before the private completion can publish a partial result.
func sequenceInput(fn *ir.Func, stmt ir.Node) bool {
	as, ok := stmt.(*ir.AssignStmt)
	if !ok || !as.Def || as.Y == nil || directTarget(as.Y) == nil || len(as.Y.Init()) != 0 {
		return false
	}
	x := recordLocal(fn, as)
	return x != nil && x.Defn == as && recordDecl(as, x) && scalar(x.Type())
}

// Reserve the maximum number of elements across paths through a
// writer. Distinguish the number of syntactic stores from the number
// executed per invocation. The mutex audit separately proves that all
// conditions and payloads are fault-free and under the same guard.
func (p *sequencePlan) writer(fn *ir.Func, site *ir.GoDeferStmt, trips int64) bool {
	w := ir.OwnershipWriter{Func: fn, Launch: site, Trips: trips}
	w.PerCall = p.publications(&w, fn.Body, 0)
	if w.PerCall <= 0 || trips > (ir.MaxStackVarSize/p.elem.Size()-p.size)/w.PerCall {
		return false
	}
	p.size += trips * w.PerCall
	p.writers = append(p.writers, w)
	return true
}

func (p *sequencePlan) mentions(n ir.Node) bool {
	return anyWithHidden(n, func(n ir.Node) bool {
		x, ok := n.(*ir.Name)
		return ok && x.Canonical() == p.root
	})
}

// Return -1 if a path cannot be accounted for. Each nested region
// must release only its own locks and rejoin at its incoming depth.
func (p *sequencePlan) publications(w *ir.OwnershipWriter, body ir.Nodes, entry int) int64 {
	depth := entry
	var count int64
	for _, stmt := range body {
		if call, ok := stmt.(*ir.CallExpr); ok {
			x, sel := directSyncCall(call)
			if x == nil || !mutexType(x.Type()) || sel.Sel == nil {
				return -1
			}
			switch sel.Sel.Name {
			case "Lock":
				depth++
			case "Unlock":
				depth--
			default:
				return -1
			}
			if depth < entry {
				return -1
			}
			continue
		}
		switch n := stmt.(type) {
		case *ir.IfStmt:
			if depth == 0 || len(n.Init()) != 0 || p.mentions(n.Cond) {
				return -1
			}
			then := p.publications(w, n.Body, depth)
			other := p.publications(w, n.Else, depth)
			if then < 0 || other < 0 {
				return -1
			}
			p.variable = p.variable || then != other
			count += max(then, other)
			continue
		case *ir.BlockStmt:
			if len(n.Init()) != 0 {
				return -1
			}
			part := p.publications(w, n.List, depth)
			if part < 0 {
				return -1
			}
			count += part
			continue
		}
		usesRoot := p.mentions(stmt)
		if depth == 0 && !usesRoot && sequenceInput(w.Func, stmt) {
			continue
		}
		if depth == 0 || stmt.Op() != ir.OAS && stmt.Op() != ir.OASOP {
			return -1
		}
		if !usesRoot {
			continue
		}
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || as.Def || as.Y == nil || len(as.Init()) != 0 {
			return -1
		}
		x, ok := as.X.(*ir.Name)
		if !ok || !x.IsClosureVar() || x.Canonical() != p.root || x.Addrtaken() {
			return -1
		}
		var value ir.Node
		if p.chain != nil {
			c := *p.chain
			c.head = x
			value = c.push(as.Y, p.elem)
		} else if selfAppend(as, x) {
			call := as.Y.(*ir.CallExpr)
			if !call.IsDDD && len(call.Args) == 2 && len(call.Init()) == 0 && len(call.KeepAlive) == 0 {
				value = call.Args[1]
			}
		}
		if value == nil || anyWithHidden(value, func(n ir.Node) bool { return n == x }) {
			return -1
		}
		count++
		p.values[as] = value
		w.Stores = append(w.Stores, as)
	}
	if depth != entry {
		return -1
	}
	return count
}

func (p *sequencePlan) reader(stmt ir.Node) bool {
	if p.chain != nil {
		loop, ok := stmt.(*ir.ForStmt)
		if !ok || len(loop.Init()) != 1 || loop.Label != nil {
			return false
		}
		init, ok := loop.Init()[0].(*ir.AssignStmt)
		return ok && init.Y == p.root && p.chain.cursor(loop, init) != nil
	}
	// A slice and its initialized array have identical indexed reads
	// and length. Capacity, nilness and the header itself can differ.
	var walk nodeWalk
	walk.visit = func(n ir.Node) bool {
		writes := false
		storageTargets(n, func(dst ir.Node) {
			if anyWithHidden(dst, func(v ir.Node) bool { return v == p.root }) {
				writes = true
			}
		})
		if writes {
			return true
		}
		if n == p.root {
			switch v := walk.parent.(type) {
			case *ir.IndexExpr:
				return v.Op() != ir.OINDEX || v.X != n
			case *ir.UnaryExpr:
				return v.Op() != ir.OLEN || v.X != n || len(v.Init()) != 0
			case *ir.RangeStmt:
				return v.X != n
			}
			return true
		}
		return walk.children(n)
	}
	return !walk.visit(stmt)
}

func (p *sequencePlan) lower(pkg *ir.Package, main *ir.Func, decl *ir.AssignStmt, written map[*ir.Name]bool) {
	pos := decl.Pos()
	array := types.NewArray(p.elem, p.size)
	types.CalcSize(array)
	data := main.NewLocal(pos, typecheck.LookupNum(".ownershipSequence", len(pkg.OwnershipSequences)), array)
	if p.chain != nil {
		p.chain.values = data
	}
	count := ir.NewNameAt(pos, typecheck.LookupNum("ownership.next", len(pkg.Externs)), types.Types[types.TINT])
	count.Class = ir.PEXTERN
	pkg.Externs = append(pkg.Externs, count)
	seq := &ir.OwnershipSequence{Local: data, Count: count, Writers: p.writers}
	var length *ir.Name
	if p.variable {
		length = main.NewLocal(pos, typecheck.LookupNum(".ownershipLength", len(pkg.OwnershipSequences)), count.Type())
		seq.Snapshot = ir.NewAssignStmt(pos, length, count)
		seq.Snapshot.Def = true
		seq.Snapshot.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, length))
		length.Defn = seq.Snapshot
	}
	pkg.OwnershipSequences = append(pkg.OwnershipSequences, seq)
	data.Defn = decl
	decl.X = data
	decl.Init()[0].(*ir.Decl).X = data
	written[data] = true
	main.Dcl = slices.DeleteFunc(main.Dcl, func(x *ir.Name) bool { return x == p.root })
	if p.chain != nil {
		for i, stmt := range main.Body {
			if loop, ok := stmt.(*ir.ForStmt); ok && len(loop.Init()) == 1 {
				if init, ok := loop.Init()[0].(*ir.AssignStmt); ok && init.Y == p.root {
					main.Body[i] = p.chain.traversal(loop, init, length)
				}
			}
		}
	} else {
		var reads []*ir.IndexExpr
		var edit func(ir.Node) ir.Node
		edit = func(n ir.Node) ir.Node {
			if v, ok := n.(*ir.UnaryExpr); ok && v.Op() == ir.OLEN && v.X == p.root {
				if length != nil {
					return length
				}
				return ir.NewBasicLit(v.Pos(), v.Type(), constant.MakeInt64(p.size))
			}
			if length != nil {
				switch v := n.(type) {
				case *ir.RangeStmt:
					if v.X == p.root {
						limitSequenceRange(main, v, length)
					}
				case *ir.IndexExpr:
					if v.X == p.root {
						reads = append(reads, v)
					}
				}
			}
			if n == p.root {
				return data
			}
			ir.EditChildrenWithHidden(n, edit)
			return n
		}
		ir.EditChildrenWithHidden(main, edit)
		if len(reads) != 0 {
			checkPrefixIndices(main, length, reads)
		}
	}
	for _, fn := range pkg.Funcs {
		fn.ClosureVars = slices.DeleteFunc(fn.ClosureVars, func(v *ir.Name) bool { return v.Canonical() == p.root })
	}
	for _, w := range p.writers {
		fn := w.Func
		capture := ir.NewClosureVar(pos, fn, data)
		ir.WithFunc(fn, func() {
			var lower func(ir.Nodes) ir.Nodes
			lower = func(list ir.Nodes) ir.Nodes {
				var body ir.Nodes
				for _, stmt := range list {
					switch n := stmt.(type) {
					case *ir.IfStmt:
						n.Body = lower(n.Body)
						n.Else = lower(n.Else)
					case *ir.BlockStmt:
						n.List = lower(n.List)
					}
					body.Append(stmt)
					as, _ := stmt.(*ir.AssignStmt)
					if v := p.values[as]; v != nil {
						as.X = typecheck.Expr(ir.NewIndexExpr(as.Pos(), capture, count))
						as.Y = v
						body.Append(typecheck.Stmt(ir.NewAssignOpStmt(as.Pos(), ir.OADD, count, ir.NewInt(as.Pos(), 1))))
					}
				}
				return body
			}
			fn.Body = lower(fn.Body)
		})
	}
}

// The backing array is zero-initialized. Do not expose the unused tail
// through the range body or an assignment to an existing range target.
func limitSequenceRange(main *ir.Func, loop *ir.RangeStmt, length *ir.Name) {
	pos := loop.Pos()
	if !loop.Def && (loop.Key != nil || loop.Value != nil) {
		reject(loop, "range over a variable publication needs fresh iteration variables")
		return
	}
	if loop.Key == nil || ir.IsBlank(loop.Key) {
		key := main.NewLocal(pos, typecheck.LookupNum(".ownershipIndex", len(main.Dcl)), length.Type())
		key.Defn = loop
		loop.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, key))
		loop.Key = key
		loop.Def = true
	}
	test := typecheck.Expr(ir.NewBinaryExpr(pos, ir.OGE, loop.Key, length))
	stop := typecheck.Stmt(ir.NewIfStmt(pos, test, ir.Nodes{ir.NewBranchStmt(pos, ir.OBREAK, nil)}, nil))
	loop.Body = append(ir.Nodes{stop}, loop.Body...)
}
