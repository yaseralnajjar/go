// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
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
}

type indexPlans map[*ir.Func]*privateIndex

func planIndices(pkg *ir.Package) indexPlans {
	var plans indexPlans
	for _, fn := range pkg.Funcs {
		if !concreteBody(fn) || types.IsExported(fn.Sym().Name) || fn.Sym().Linkname != "" || fn.Type().IsVariadic() || fn.Pragma&^ir.Noinline != 0 {
			continue
		}
		ir.VisitList(fn.Body, func(v ir.Node) {
			idx, ok := v.(*ir.IndexExpr)
			if !ok || idx.Op() != ir.OINDEX || !idx.X.Type().IsArray() || idx.X.Type().NumElem() == 0 {
				return
			}
			p, ok := idx.Index.(*ir.Name)
			if !ok || p.Class != ir.PPARAM || p.Curfn != fn || p.Type() != types.Types[types.TINT] || p.Addrtaken() || ir.Reassigned(p) {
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
					plan = &privateIndex{interval: ir.OwnershipRange{Param: i, High: idx.X.Type().NumElem() - 1}, calls: make(map[*ir.CallExpr]ir.Node)}
					plans[fn] = plan
					break
				}
			}
			if plan != nil && fn.Type().Param(plan.interval.Param).Nname == p {
				plan.interval.High = min(plan.interval.High, idx.X.Type().NumElem()-1)
				plan.uses = append(plan.uses, idx)
			}
		})
	}
	return plans
}

func (plans indexPlans) verify(pkg *ir.Package) {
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
					delete(plans, x.Func)
				}
			}
		}
		return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return visit(child, n) })
	}
	for _, fn := range pkg.Funcs {
		for _, stmt := range fn.Body {
			visit(stmt, fn)
		}
	}
	for fn, plan := range plans {
		if len(plan.calls) == 0 {
			continue
		}
		for _, idx := range plan.uses {
			if idx.Bounded() || idx.Index != fn.Type().Param(plan.interval.Param).Nname ||
				!idx.X.Type().IsArray() || idx.X.Type().NumElem() <= plan.interval.High {
				continue
			}
			idx.SetBounded(true)
			// This fact must never reach an unseen caller via export data.
			fact := pkg.OwnershipSummaries[fn]
			fact.Frozen = true
			saveSummary(pkg, fn, fact)
		}
	}
}
