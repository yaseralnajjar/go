// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Save the obligations proved by the frame audit, independently of the
// operands of the calls we are about to share. Results and defers have
// already been evaluated before the first release.
func (a *fixedAudit) recordReturn(block *ir.BlockStmt, result ir.Node, live []*ir.Name) {
	p, ok := result.(*ir.Name)
	if !ok || !scalar(p.Type()) {
		return
	}
	e := ir.OwnershipEpilogue{Block: block, Result: p, Releases: make([]ir.OwnershipRelease, len(live))}
	for i, x := range live {
		e.Releases[i] = ir.OwnershipRelease{Owner: x, Bytes: a.owners[x].bytes}
	}
	a.returns = append(a.returns, e)
}

func (a *fixedAudit) shareReturns(fn *ir.Func) {
	// Scalar replacement can eliminate individual releases.
	if !validEpilogue(fn, a.returns) {
		return
	}
	pkg := typecheck.Target
	if pkg.OwnershipEpilogues == nil {
		pkg.OwnershipEpilogues = make(map[*ir.Func][]ir.OwnershipEpilogue)
	}
	pkg.OwnershipEpilogues[fn] = a.returns
}

// Check every tail before modifying any of them. A pass between verification
// and walk must not change which allocations a return releases.
func validEpilogue(fn *ir.Func, plan []ir.OwnershipEpilogue) bool {
	if len(plan) < 2 || fn.Type().NumResults() != 1 {
		return false
	}
	t := fn.Type().Result(0).Type
	if !scalar(t) {
		return false
	}
	blocks := make(map[*ir.BlockStmt]bool, len(plan))
	seen := make(map[*ir.Name]*ir.BlockStmt)
	for _, e := range plan {
		if e.Block == nil || blocks[e.Block] || len(e.Releases) < 2 || len(e.Block.List) <= len(e.Releases) {
			return false
		}
		blocks[e.Block] = true
		body := e.Block.List
		ret, ok := body[len(body)-1].(*ir.ReturnStmt)
		if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 || e.Result == nil || ret.Results[0] != e.Result ||
			!types.Identical(e.Result.Type(), t) || !e.Result.AutoTemp() && e.Result.Class != ir.PPARAMOUT {
			return false
		}
		for j, r := range e.Releases {
			p := r.Owner
			if p == nil || seen[p] == e.Block || !p.Type().IsPtr() && !p.Type().IsSlice() ||
				!staticFree(body[len(body)-2-j], p, r.Bytes) {
				return false
			}
			seen[p] = e.Block
		}
	}
	// LowerReturns rewrites each recorded block exactly once.
	count := 0
	var visit func(ir.Node) bool
	visit = func(n ir.Node) bool {
		if b, ok := n.(*ir.BlockStmt); ok {
			if pending, recorded := blocks[b]; recorded {
				if !pending {
					return true
				}
				blocks[b] = false
				count++
			}
		}
		return ir.DoChildrenWithHidden(n, visit)
	}
	for _, n := range fn.Body {
		if visit(n) {
			return false
		}
	}
	return count == len(plan)
}

// A release can be shared only when the entire remaining cleanup agrees.
// Intern tails from the return backwards. Each node precedes all of its
// callers in the list, so reverse order needs only forward jumps.
type releaseTail struct {
	next    *releaseTail
	call    ir.Node
	depth   int
	returns int
	inputs  int // distinct predecessor releases and direct return sites
	label   *types.Sym
}

func releaseTails(plan []ir.OwnershipEpilogue) (entries, tails []*releaseTail) {
	type key struct {
		release ir.OwnershipRelease
		next    *releaseTail
	}
	known := make(map[key]*releaseTail)
	for _, e := range plan {
		var next *releaseTail
		body := e.Block.List
		for i, r := range e.Releases {
			k := key{r, next}
			tail := known[k]
			if tail == nil {
				tail = &releaseTail{next: next, call: body[len(body)-2-i], depth: i + 1}
				if next != nil {
					next.inputs++
				}
				tails = append(tails, tail)
				known[k] = tail
			}
			tail.returns++
			next = tail
		}
		next.inputs++
		entries = append(entries, next)
	}
	return entries, tails
}

// LowerReturns leaves unique releases in place. At a common suffix it
// saves the scalar and jumps to the first shared release. Straight-line
// runs between joins need no extra labels or branches.
func LowerReturns(fn *ir.Func, plan []ir.OwnershipEpilogue) {
	if !validEpilogue(fn, plan) {
		base.FatalfAt(fn.Pos(), "ownership: verified return cleanup changed in %v", fn)
	}
	entries, tails := releaseTails(plan)
	var result *ir.Name
	for _, t := range tails {
		// Keep the existing minimum of two releases per shared suffix.
		if t.depth >= 2 && t.inputs >= 2 {
			if result == nil {
				result = typecheck.TempAt(t.call.Pos(), fn, fn.Type().Result(0).Type)
			}
			t.label = typecheck.AutoLabel(".ownership")
		}
	}
	if result == nil {
		return
	}
	for i, t := range entries {
		for t != nil && t.label == nil {
			t = t.next
		}
		if t == nil {
			continue
		}
		e := plan[i]
		body := e.Block.List
		pos := body[len(body)-1].Pos()
		assign := ir.NewAssignStmt(pos, result, e.Result)
		n := len(body) - 1 - t.depth
		e.Block.List = append(body[:n:n], typecheck.Stmt(assign), ir.NewBranchStmt(pos, ir.OGOTO, t.label))
	}
	for _, t := range slices.Backward(tails) {
		if t.label == nil {
			continue
		}
		pos := t.call.Pos()
		if base.Flag.LowerM > 1 {
			base.WarnfAt(fn.Pos(), "ownership: shared cleanup of %d allocations across %d returns in %v", t.depth, t.returns, fn)
		}
		fn.Body = append(fn.Body, ir.NewLabelStmt(pos, t.label), t.call)
		t = t.next
		for t != nil && t.label == nil {
			fn.Body = append(fn.Body, t.call)
			t = t.next
		}
		if t != nil {
			fn.Body = append(fn.Body, ir.NewBranchStmt(pos, ir.OGOTO, t.label))
		} else {
			fn.Body = append(fn.Body, typecheck.Stmt(ir.NewReturnStmt(pos, ir.Nodes{result})))
		}
	}
}
