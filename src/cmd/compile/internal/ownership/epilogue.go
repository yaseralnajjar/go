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

// An epilogue groups returns with identical static cleanup. The checker
// stages the result and executes any deferred calls before the first free.
type epilogue struct {
	owners []*ir.Name
	blocks []*ir.BlockStmt
}

func (e *epilogue) consider(block *ir.BlockStmt, live []*ir.Name) {
	if len(e.blocks) == 0 {
		e.owners = slices.Clone(live)
	} else if !slices.Equal(e.owners, live) {
		return
	}
	e.blocks = append(e.blocks, block)
}

// Share only the terminal sequence of direct frees, preserving every
// result evaluation, branch and defer at its original program point.
// The enclosing function has a result, so no path falls off its end.
func (a *fixedAudit) shareReturns(fn *ir.Func) {
	e := &a.epilogue
	if len(e.blocks) < 2 || fn.Type().NumResults() != 1 {
		return
	}
	plan := ir.OwnershipEpilogue{Blocks: e.blocks, Releases: make([]ir.OwnershipRelease, len(e.owners))}
	for i, p := range e.owners {
		plan.Releases[i] = ir.OwnershipRelease{Owner: p, Bytes: a.owners[p].bytes}
	}
	// Scalar replacement may already have eliminated a release.
	if !validEpilogue(fn, plan) {
		return
	}
	pkg := typecheck.Target
	if pkg.OwnershipEpilogues == nil {
		pkg.OwnershipEpilogues = make(map[*ir.Func]ir.OwnershipEpilogue)
	}
	pkg.OwnershipEpilogues[fn] = plan
}

// Check every tail before modifying any of them. A pass between verification
// and walk must not change which allocations a return releases.
func validEpilogue(fn *ir.Func, plan ir.OwnershipEpilogue) bool {
	if len(plan.Blocks) < 2 || len(plan.Releases) < 2 || fn.Type().NumResults() != 1 {
		return false
	}
	t := fn.Type().Result(0).Type
	for _, block := range plan.Blocks {
		body := block.List
		if len(body) <= len(plan.Releases) {
			return false
		}
		ret, ok := body[len(body)-1].(*ir.ReturnStmt)
		if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 {
			return false
		}
		result, ok := ret.Results[0].(*ir.Name)
		if !ok || !types.Identical(result.Type(), t) || !result.AutoTemp() && result.Class != ir.PPARAMOUT {
			return false
		}
		for i, drop := range plan.Releases {
			if !staticFree(body[len(body)-2-i], drop.Owner, drop.Bytes) {
				return false
			}
		}
	}
	return true
}

// LowerReturns inserts only forward jumps to a fresh terminal label.
// Like switch lowering, this runs in walk, after the scheduler's check
// for unbounded control flow and before expression ordering.
func LowerReturns(fn *ir.Func, plan ir.OwnershipEpilogue) {
	if !validEpilogue(fn, plan) {
		base.FatalfAt(fn.Pos(), "ownership: verified return cleanup changed in %v", fn)
	}
	count := len(plan.Releases)
	t := fn.Type().Result(0).Type
	first := plan.Blocks[0].List
	pos := first[len(first)-1].Pos()
	result := typecheck.TempAt(pos, fn, t)
	label := typecheck.AutoLabel(".ownership")
	fn.Body = append(fn.Body, ir.NewLabelStmt(pos, label))
	fn.Body = append(fn.Body, first[len(first)-1-count:len(first)-1]...)
	fn.Body = append(fn.Body, typecheck.Stmt(ir.NewReturnStmt(pos, ir.Nodes{result})))
	for _, block := range plan.Blocks {
		body := block.List
		ret := body[len(body)-1].(*ir.ReturnStmt)
		assign := ir.NewAssignStmt(ret.Pos(), result, ret.Results[0])
		block.List = append(body[:len(body)-1-count], typecheck.Stmt(assign), ir.NewBranchStmt(ret.Pos(), ir.OGOTO, label))
	}
	if base.Flag.LowerM > 1 {
		base.WarnfAt(fn.Pos(), "ownership: shared cleanup of %d allocations across %d returns in %v", count, len(plan.Blocks), fn)
	}
}
