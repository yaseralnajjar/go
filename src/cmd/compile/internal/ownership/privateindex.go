// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A private helper can use a caller's choice of array column. Record
// candidate checks first. Only commit a bound after checking all callers,
// including uses introduced by lowering.
type privateIndex struct {
	interval ir.OwnershipRange
	uses     []*ir.IndexExpr
	calls    map[*ir.CallExpr]ir.Node
	required []*ir.IndexExpr // immutable row projections must discharge their bounds
	invalid  bool
}

type indexPlans map[*ir.Func]*privateIndex

// Only the defining package knows the original slice length. The
// initializer pass has already excluded earlier dynamic observations.
func (lengths tableLengths) indexLength(idx *ir.IndexExpr) int64 {
	if idx.X.Type().IsArray() {
		return idx.X.Type().NumElem()
	}
	if x, ok := idx.X.(*ir.Name); ok && rowTable(x) {
		return lengths[x]
	}
	return 0
}

func planIndices(pkg *ir.Package, lengths tableLengths) indexPlans {
	var plans indexPlans
	for _, fn := range pkg.Funcs {
		if !concreteBody(fn) || types.IsExported(fn.Sym().Name) || fn.Sym().Linkname != "" || fn.Type().IsVariadic() || fn.Pragma&^ir.Noinline != 0 {
			continue
		}
		ir.VisitList(fn.Body, func(v ir.Node) {
			idx, ok := v.(*ir.IndexExpr)
			if !ok || idx.Op() != ir.OINDEX || lengths.indexLength(idx) <= 0 {
				return
			}
			p, ok := idx.Index.(*ir.Name)
			if !ok || p.Class != ir.PPARAM || p.Curfn != fn || !p.Type().IsInteger() || p.Addrtaken() || ir.Reassigned(p) {
				return
			}
			plan := plans[fn]
			if plan == nil {
				for i, f := range fn.Type().Params() {
					if f.Nname != p {
						continue
					}
					if plans == nil {
						plans = make(indexPlans)
					}
					plan = &privateIndex{interval: ir.OwnershipRange{Param: i, High: lengths.indexLength(idx) - 1}, calls: make(map[*ir.CallExpr]ir.Node)}
					plans[fn] = plan
					break
				}
			}
			if plan != nil && fn.Type().Param(plan.interval.Param).Nname == p {
				plan.interval.High = min(plan.interval.High, lengths.indexLength(idx)-1)
				plan.uses = append(plan.uses, idx)
			}
		})
	}
	return plans
}

// A direct read of a constant row can wait for the same all-callers
// proof as an array index. Taking a row address still requires a local
// proof. Failure to prove a required read is a compilation error.
func (plans indexPlans) requireRow(fn *ir.Func, row *ir.IndexExpr) bool {
	p := plans[fn]
	if p == nil || !slices.Contains(p.uses, row) {
		return false
	}
	p.required = append(p.required, row)
	return true
}

// Reconstruct argument intervals at the actual call sites after
// lowering. This handles mutable counters, including loop exits whose
// bounds follow from the condition and the updates on each back edge.
func (plans indexPlans) proveArguments(fn *ir.Func) {
	selection := func(n ir.Node) (ir.Node, int64) {
		p := plans[directTarget(n)]
		if p == nil || len(p.required) == 0 {
			return nil, 0
		}
		call := n.(*ir.CallExpr)
		i := p.interval.Param
		if i >= len(call.Args) || !frameOperation(call) || p.calls[call] == call.Args[i] {
			return nil, 0
		}
		return call.Args[i], p.interval.High + 1
	}
	if !ir.Any(fn, func(n ir.Node) bool { _, size := selection(n); return size > 0 }) {
		return
	}
	for n := range proveCellIndices(fn, nil, selection) {
		p := plans[directTarget(n)]
		call := n.(*ir.CallExpr)
		p.calls[call] = call.Args[p.interval.Param]
	}
}

func (plans indexPlans) verify(pkg *ir.Package, lengths tableLengths) {
	if len(plans) == 0 {
		return
	}
	var visit func(ir.Node, ir.Node) bool
	visit = func(n, parent ir.Node) bool {
		if x, ok := n.(*ir.Name); ok && x.Class == ir.PFUNC {
			if plan := plans[x.Func]; plan != nil {
				call, ok := parent.(*ir.CallExpr)
				i := plan.interval.Param
				if !ok || call.Op() != ir.OCALLFUNC || call.Fun != x || i >= len(call.Args) || plan.calls[call] != call.Args[i] {
					plan.invalid = true
				}
			}
		}
		return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return visit(child, n) })
	}
	for _, fn := range pkg.Funcs {
		plans.proveArguments(fn)
		for _, stmt := range fn.Body {
			visit(stmt, fn)
		}
	}
	for fn, plan := range plans {
		for _, idx := range plan.uses {
			if idx.Bounded() || plan.invalid || len(plan.calls) == 0 ||
				idx.Index != fn.Type().Param(plan.interval.Param).Nname ||
				lengths.indexLength(idx) <= plan.interval.High {
				continue
			}
			idx.SetBounded(true)
			// This fact must never reach an unseen caller via export data.
			fact := pkg.OwnershipSummaries[fn]
			fact.Frozen = true
			saveSummary(pkg, fn, fact)
		}
		for _, row := range plan.required {
			if !row.Bounded() {
				reject(row, "record table requires a proven index at every call")
			}
		}
	}
}
