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

// A missing entry is acyclic. A false entry belongs to a cycle for which
// no safe descent was found. Only a true entry can grow the stack.
type recursionPlan map[*ir.Func]bool

// The first test of each function identifies its measure and the
// least possible value on the recursive path. The argument position
// can differ between members of a mutually recursive component.
type recursionMeasure struct {
	param *ir.Name
	index int
	least uint64
}

// Prove strict descent on every edge, using the same integer type
// throughout the component so a conversion cannot wrap on a cycle.
func recursiveEntries(funcs []*ir.Func) recursionPlan {
	var guarded recursionPlan
	ir.VisitFuncsBottomUp(funcs, func(group []*ir.Func, recursive bool) {
		if !recursive {
			return
		}
		if guarded == nil {
			guarded = make(recursionPlan)
		}
		for _, fn := range group {
			guarded[fn] = false
		}
		var typ *types.Type
		measures := make(map[*ir.Func]recursionMeasure, len(group))
		for _, fn := range group {
			m := measureOf(fn)
			if m.param == nil || typ != nil && m.param.Type() != typ {
				return
			}
			typ = m.param.Type()
			measures[fn] = m
		}
		for _, fn := range group {
			if !descendingRecursion(fn, measures) {
				return
			}
		}
		for _, fn := range group {
			guarded[fn] = true
		}
	})
	return guarded
}

func recursionConstant(n ir.Node) (uint64, bool) {
	if len(n.Init()) != 0 || !ir.IsConst(n, constant.Int) {
		return 0, false
	}
	return constant.Uint64Val(n.Val())
}

func measureOf(fn *ir.Func) recursionMeasure {
	if !concreteBody(fn) || len(fn.Body) < 2 {
		return recursionMeasure{}
	}
	first, ok := fn.Body[0].(*ir.IfStmt)
	if !ok || len(first.Init()) != 0 || len(first.Body) != 1 || len(first.Else) != 0 {
		return recursionMeasure{}
	}
	if op := first.Body[0].Op(); op != ir.ORETURN && op != ir.OPANIC {
		return recursionMeasure{}
	}
	test, ok := first.Cond.(*ir.BinaryExpr)
	if !ok || len(test.Init()) != 0 {
		return recursionMeasure{}
	}
	p, ok := test.X.(*ir.Name)
	if !ok || p.Class != ir.PPARAM || !p.Type().IsInteger() || ir.Reassigned(p) {
		return recursionMeasure{}
	}
	k, ok := recursionConstant(test.Y)
	if !ok {
		return recursionMeasure{}
	}
	least := recursionFloor(test.Op(), p.Type().IsSigned(), k)
	if least != 0 {
		for i, f := range fn.Type().Params() {
			if f.Nname == p {
				return recursionMeasure{p, i, least}
			}
		}
	}
	return recursionMeasure{}
}

// Zero denotes no proof. On a signed argument a test for equality
// with zero would still admit negative values on the recursive path.
func recursionFloor(op ir.Op, signed bool, k uint64) uint64 {
	switch op {
	case ir.OLE:
		return k + 1 // overflow also gives no proof
	case ir.OLT:
		return k
	case ir.OEQ:
		if !signed && k == 0 {
			return 1
		}
	}
	return 0
}

func decreasingStep(op ir.Op, least, step uint64) bool {
	if least == 0 || step == 0 {
		return false
	}
	switch op {
	case ir.OSUB:
		return step <= least // cannot underflow
	case ir.ODIV:
		return step > 1
	case ir.ORSH:
		return true
	}
	return false
}

func descendingRecursion(fn *ir.Func, measures map[*ir.Func]recursionMeasure) bool {
	m := measures[fn]
	seen := false
	for i, stmt := range fn.Body {
		if ir.Any(stmt, func(n ir.Node) bool {
			callee, ok := measures[directTarget(n)]
			if !ok {
				return false
			}
			call := n.(*ir.CallExpr)
			// No recursive edge may precede the base-case return.
			if i == 0 || len(call.Args) <= callee.index || len(call.Init()) != 0 || call.GoDefer {
				return true
			}
			step, ok := call.Args[callee.index].(*ir.BinaryExpr)
			if !ok || len(step.Init()) != 0 || step.X != m.param || step.Type() != m.param.Type() {
				return true
			}
			k, ok := recursionConstant(step.Y)
			seen = true
			return !ok || !decreasingStep(step.Op(), m.least, k)
		}) {
			return false
		}
	}
	return seen
}

// The caller already reserved room for the current activation. A base
// case that returns immediately needs no space for a successor. Inspect
// the final IR so cleanup, result conversions and hidden calls cannot
// run ahead of the first stack check. Keep the entry check for every
// form other than returning constants and unmodified scalar arguments.
func skipLeafCheck(fn *ir.Func) bool {
	if measureOf(fn).param == nil {
		return false
	}
	first := fn.Body[0].(*ir.IfStmt)
	ret, ok := first.Body[0].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != fn.Type().NumResults() {
		return false
	}
	for _, x := range ret.Results {
		if len(x.Init()) != 0 || !scalar(x.Type()) {
			return false
		}
		if x.Op() != ir.OLITERAL {
			p, ok := x.(*ir.Name)
			if !ok || p.Class != ir.PPARAM || p.Curfn != fn {
				return false
			}
		}
	}
	// Linear descent saves just one check over the entire chain. Keep
	// its original spill placement. Branching descent can avoid a check
	// on every leaf, a substantial fraction of all activations.
	calls := 0
	return ir.Any(fn, func(n ir.Node) bool {
		if directTarget(n) == fn {
			calls++
		}
		return calls >= 2
	})
}

// The linker measures one activation with recursive edges cut and
// requires the check to precede all calls, including recursive calls.
func guardRecursion(fn *ir.Func) {
	ir.WithFunc(fn, func() {
		check := typecheck.Call(fn.Pos(), typecheck.LookupRuntime("ownershipStackCheck"), nil, false)
		at := 0
		if skipLeafCheck(fn) {
			at = 1
		}
		fn.Body = slices.Insert(fn.Body, at, check)
	})
	fn.Pragma |= ir.Noinline
}
