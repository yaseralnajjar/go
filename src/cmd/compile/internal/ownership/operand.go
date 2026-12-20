// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

type operandPlan struct {
	steps []operandStep
	keep  int
}

// Trailing scalar calls can stay in the original expression.
func (p *operandPlan) prefix() []operandStep { return p.steps[:p.keep] }

func (p *operandPlan) scalar(slot *ir.Node) bool {
	n := *slot
	if n == nil || len(n.Init()) != 0 || n.Type() == nil || !scalar(n.Type()) {
		return false
	}
	switch n.Op() {
	case ir.OCALLFUNC:
		if directTarget(n) == nil || n.(*ir.CallExpr).GoDefer {
			return false
		}
	case ir.OINDEX:
		// A fresh fixed slice is private to this read. A constant
		// index below its length cannot trap or depend on a later
		// call. Capacity alone is insufficient.
		ix := n.(*ir.IndexExpr)
		if len(ix.Index.Init()) != 0 {
			return false
		}
		index := uint64(bound(ix.Index, -1))
		switch x := ix.X.(type) {
		case *ir.CallExpr:
			fact, ok := fixedCallee(x)
			if !ok || index >= fact.SliceLen {
				return false
			}
		case *ir.MakeExpr:
			size, ok := constantMake(x)
			if !ok || index >= uint64(size.length) {
				return false
			}
		default:
			return false
		}
	case ir.ODEREF, ir.OLEN, ir.OCAP:
	case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE:
		// A string comparison consumes both inputs here. Save its
		// boolean result before leaving the temporary scope, even
		// when this comparison is part of a parallel assignment.
		if !n.(*ir.BinaryExpr).X.Type().IsString() {
			return eagerOperands(n, p.scalar)
		}
	default:
		return eagerOperands(n, p.scalar)
	}
	inputs := temporaryInputs(n)
	if len(inputs) == 0 && n.Op() != ir.OCALLFUNC {
		return false
	}
	p.steps = append(p.steps, operandStep{slot: slot, inputs: inputs})
	if len(inputs) != 0 {
		p.keep = len(p.steps)
	}
	return true
}

func (p *operandPlan) owner(slot *ir.Node) bool {
	// Preserve a change of slice name at the call. The ordinary
	// conversion checks still see its source and destination types.
	if v, ok := (*slot).(*ir.ConvExpr); ok && v.Op() == ir.OCONVNOP && len(v.Init()) == 0 && view(v.Type()) && view(v.X.Type()) {
		slot = &v.X
	}
	owner := temporaryOwner(*slot)
	if owner == nil {
		return false
	}
	p.steps = append(p.steps, operandStep{slot: slot, owner: owner})
	p.keep = len(p.steps)
	return true
}

// Preserve lexical call order, leaving ordinary reads in place as in
// walk/order.go. Never move a call out of a short-circuit expression,
// across a possible trap, or past an argument with unknown effects.
// Inspect the whole prefix before editing any source operand.
func temporaryInputs(v ir.Node) []operandStep {
	var p operandPlan
	switch n := v.(type) {
	case *ir.StarExpr:
		if n.Op() == ir.ODEREF {
			p.owner(&n.X)
		}
	case *ir.UnaryExpr:
		switch n.Op() {
		case ir.OLEN, ir.OCAP:
			if n.X.Type().IsSlice() || n.X.Type().IsString() {
				p.owner(&n.X)
			}
		default:
			eagerOperands(v, p.scalar)
		}
	case *ir.IndexExpr:
		if n.Op() == ir.OINDEX && (n.X.Type().IsSlice() || n.X.Type().IsString()) {
			p.owner(&n.X)
		}
	case *ir.CallExpr:
		fn := directTarget(n)
		if fn == nil || n.GoDefer || n.IsDDD {
			return nil
		}
		sig := fn.Type()
		if sig.Recv() != nil || sig.HasShape() || sig.NumResults() > 1 || sig.NumResults() == 1 && !scalar(sig.Result(0).Type) {
			return nil
		}
		live := false
		for i := range n.Args {
			if p.owner(&n.Args[i]) {
				live = true
			} else if !p.scalar(&n.Args[i]) {
				break
			}
		}
		// A direct temporary remains live while later arguments run.
		// Give their calls a statement boundary so an unwind can
		// release the acquired prefix before leaving this scope.
		if live {
			return p.steps
		}
	default:
		eagerOperands(v, func(slot *ir.Node) bool {
			x := *slot
			if x.Type() != nil && x.Type().IsString() {
				return len(x.Init()) == 0 && (x.Op() == ir.ONAME || x.Op() == ir.OLITERAL || p.owner(slot))
			}
			return p.scalar(slot)
		})
	}
	return p.prefix()
}
