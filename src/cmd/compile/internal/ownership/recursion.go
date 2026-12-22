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
	param      *ir.Name
	index      int
	least      uint64
	signedZero bool // requires nonnegative inputs on entry to the component
}

// Prove strict descent on every cycle, using the same parameter type
// throughout the component so a conversion cannot wrap on a cycle.
func recursiveEntries(funcs []*ir.Func) recursionPlan {
	var guarded recursionPlan
	entries := recursionIndex{funcs: funcs}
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
		level := make(map[*ir.Func][]*ir.Func)
		for _, fn := range group {
			if !entries.checkEdges(fn, measures, level) {
				return
			}
			m := measures[fn]
			if m.signedZero && !entries.nonnegative(fn, m.index, func(site recursionSite) bool {
				_, internal := measures[site.caller]
				return internal
			}) {
				return
			}
		}
		if !acyclicCalls(level) {
			return
		}
		for _, fn := range group {
			guarded[fn] = true
		}
	})
	return guarded
}

// Build once per pass. Reductions replace recursive calls with loops,
// so the stack analysis indexes the resulting bodies independently.
type recursionIndex struct {
	funcs  []*ir.Func
	sites  map[*ir.Func][]recursionSite
	writes map[*ir.Func]*ir.ReassignOracle
}

type recursionSite struct {
	caller *ir.Func
	call   *ir.CallExpr // nil for a reference other than a direct call
}

// Index references once, and only if a component needs a proof at its
// callers. An indirect use makes the entry argument unknown.
func recursionSites(funcs []*ir.Func) map[*ir.Func][]recursionSite {
	sites := make(map[*ir.Func][]recursionSite)
	for _, caller := range funcs {
		var visit func(ir.Node, ir.Node)
		visit = func(n, parent ir.Node) {
			if x, ok := n.(*ir.Name); ok && x.Class == ir.PFUNC && x.Func != nil && x.Sym().Pkg == types.LocalPkg {
				site := recursionSite{caller: caller}
				if call, ok := parent.(*ir.CallExpr); ok && directTarget(call) == x.Func && call.Fun == x && !call.GoDefer && !slices.Contains(call.Args, n) {
					site.call = call
				}
				sites[x.Func] = append(sites[x.Func], site)
				return
			}
			ir.DoChildrenWithHidden(n, func(child ir.Node) bool { visit(child, n); return false })
		}
		for _, stmt := range caller.Body {
			visit(stmt, caller)
		}
	}
	return sites
}

// Only the main package has no future importers. Internal edges have
// a separate proof of descent. Check every other argument at its use.
func (idx *recursionIndex) nonnegative(fn *ir.Func, index int, internal func(recursionSite) bool) bool {
	if types.LocalPkg.Name != "main" || fn.Sym().Pkg != types.LocalPkg || !privateHelper(fn) || fn.Type().Recv() != nil {
		return false
	}
	if idx.sites == nil {
		idx.sites = recursionSites(idx.funcs)
	}
	for _, site := range idx.sites[fn] {
		if site.call == nil || len(site.call.Args) <= index {
			return false
		}
		if internal(site) {
			continue
		}
		arg := site.call.Args[index]
		if arg.Type() != fn.Type().Param(index).Type || !idx.nonnegativeArgument(site.caller, arg) {
			return false
		}
	}
	return len(idx.sites[fn]) != 0
}

// operand follows immutable copies without stripping conversions.
// A narrower length or a change of signedness can change the measure.
// Stop at any unproved name. The declaration count bounds the walk
// even if a malformed definition refers back to itself.
func (idx *recursionIndex) operand(fn *ir.Func, v ir.Node) ir.Node {
	if fn == nil {
		return v
	}
	for range fn.Dcl {
		x, ok := v.(*ir.Name)
		if !ok || x.Class != ir.PAUTO || x.Curfn != fn || x.Addrtaken() || x.IsClosureVar() {
			return v
		}
		def, ok := x.Defn.(*ir.AssignStmt)
		if !ok || !def.Def || def.X != x || def.Y == nil || def.Y.Type() != x.Type() {
			return v
		}
		if idx.writes == nil {
			idx.writes = make(map[*ir.Func]*ir.ReassignOracle)
		}
		if idx.writes[fn] == nil {
			var writes ir.ReassignOracle
			writes.Init(fn)
			idx.writes[fn] = &writes
		}
		if idx.writes[fn].Reassigned(x) {
			return v
		}
		v = def.Y
	}
	return v
}

func (idx *recursionIndex) nonnegativeArgument(caller *ir.Func, v ir.Node) bool {
	v = idx.operand(caller, v)
	switch v.Op() {
	case ir.OLEN, ir.OCAP:
		return true
	case ir.OAND:
		mask := v.(*ir.BinaryExpr)
		_, left := recursionConstant(mask.X)
		_, right := recursionConstant(mask.Y)
		return left || right
	case ir.OCONV:
		src := v.(*ir.ConvExpr).X.Type()
		return src.IsInteger() && !src.IsSigned() && src.Size() < v.Type().Size()
	}
	_, ok := recursionConstant(v)
	return ok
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
	if !ok || len(first.Init()) != 0 || len(first.Body) == 0 || len(first.Else) != 0 {
		return recursionMeasure{}
	}
	// The base case may do work before returning. It cannot jump
	// past the exit, and checkEdges checks the entire arm
	// for calls back into the recursive component.
	if len(first.Body) > 1 && ir.Any(first, func(n ir.Node) bool { return n.Op() == ir.OGOTO }) {
		return recursionMeasure{}
	}
	if op := first.Body[len(first.Body)-1].Op(); op != ir.ORETURN && op != ir.OPANIC {
		return recursionMeasure{}
	}
	test, ok := first.Cond.(*ir.BinaryExpr)
	if !ok || len(test.Init()) != 0 {
		return recursionMeasure{}
	}
	p, _, length := lengthBounds(test)
	var signedZero bool
	least := uint64(length)
	if p == nil {
		p, ok = test.X.(*ir.Name)
		if !ok || !p.Type().IsInteger() {
			return recursionMeasure{}
		}
		k, ok := recursionConstant(test.Y)
		if !ok {
			return recursionMeasure{}
		}
		// Signed equality is provisional. A strict decrease from a
		// positive input never goes below zero. Check the initial inputs
		// only after all parameter positions in the component are known.
		signedZero = test.Op() == ir.OEQ && k == 0 && p.Type().IsSigned()
		least = recursionFloor(test.Op(), p.Type().IsSigned(), k)
		if signedZero {
			least = 1 // conditional on the entry proof
		}
	}
	if p.Class != ir.PPARAM || ir.Reassigned(p) {
		return recursionMeasure{}
	}
	if least != 0 {
		for i, f := range fn.Type().Params() {
			if f.Nname == p {
				return recursionMeasure{p, i, least, signedZero}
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

// stepInput computes the least input for which x op k is at least
// need. Work from the outside in: (n/2)-1 needs n/2 >= 1 and thus
// n >= 2. Check against the guard before doing any arithmetic, so
// neither a large divisor nor a wide shift can wrap the proof.
func stepInput(op ir.Op, k, need, least uint64) (uint64, bool) {
	if least == 0 || need > least || k == 0 {
		return 0, false
	}
	switch op {
	case ir.OSUB:
		if k <= least-need {
			return need + k, true
		}
	case ir.ODIV:
		if k > 1 && need <= least/k {
			return need * k, true
		}
	case ir.ORSH:
		if need <= least>>k {
			return need << k, true
		}
	}
	return 0, false
}

type measureChange uint8

const (
	unknownChange measureChange = iota
	nonincreasing
	decreasing
)

// Compare the argument with the caller's measure on a successful
// call. Bounds, loans and exceptional exits are checked separately.
func (idx *recursionIndex) change(fn *ir.Func, m recursionMeasure, arg ir.Node) measureChange {
	arg = idx.operand(fn, arg)
	if arg == m.param {
		return nonincreasing
	}
	if m.param.Type().IsInteger() {
		if idx.smaller(fn, m, arg, 0) {
			return decreasing
		}
		return unknownChange
	}

	// Walk backwards through projections. A suffix cannot grow, even
	// when its low endpoint is dynamic. An explicit high endpoint can
	// expose spare capacity, so require a proof against length.
	result := nonincreasing
	seen := make(map[*ir.SliceExpr]bool)
	for arg != m.param {
		s, ok := arg.(*ir.SliceExpr)
		if !ok || seen[s] || len(s.Init()) != 0 || s.Op() != ir.OSLICE && s.Op() != ir.OSLICE3 && s.Op() != ir.OSLICESTR {
			return unknownChange
		}
		seen[s] = true
		arg = idx.operand(fn, s.X)
		if s.High != nil {
			hi := idx.operand(fn, s.High)
			src, _ := s.X.(*ir.Name)
			if src == nil || !currentLength(hi, src) {
				if arg != m.param {
					return unknownChange
				}
				if k, ok := recursionConstant(hi); ok && k < m.least || idx.smaller(fn, m, hi, 0) {
					return decreasing
				}
				return unknownChange
			}
		}
		if s.Low != nil {
			lo := idx.operand(fn, s.Low)
			if k, ok := recursionConstant(lo); ok && k > 0 || currentLength(lo, m.param) || idx.smaller(fn, m, lo, 1) {
				result = decreasing
			}
		}
	}
	return result
}

// Every accepted operation strictly decreases a positive input and
// cannot increase zero. Starting at the measured parameter, the first
// operation therefore makes progress even if a later one receives zero.
// For a sequence the starting value is len(param). A lower endpoint
// must also leave a positive amount to remove.
func (idx *recursionIndex) smaller(fn *ir.Func, m recursionMeasure, arg ir.Node, need uint64) bool {
	typ := m.param.Type()
	integer := typ.IsInteger()
	if !integer {
		typ = types.Types[types.TINT]
	}
	x := idx.operand(fn, arg)
	// Only a jump to a local definition can leave the expression tree.
	// Bound these jumps even for malformed cyclic definitions.
	for jumps := 0; jumps <= len(fn.Dcl); {
		step, ok := x.(*ir.BinaryExpr)
		if !ok || len(step.Init()) != 0 || step.Type() != typ {
			return false
		}
		k, ok := recursionConstant(idx.operand(fn, step.Y))
		if !ok {
			return false
		}
		need, ok = stepInput(step.Op(), k, need, m.least)
		if !ok {
			return false
		}
		x = idx.operand(fn, step.X)
		if integer && x == m.param || !integer && currentLength(x, m.param) {
			return true
		}
		if x != step.X {
			jumps++
		}
	}
	return false
}

func (idx *recursionIndex) checkEdges(fn *ir.Func, measures map[*ir.Func]recursionMeasure, level map[*ir.Func][]*ir.Func) bool {
	m := measures[fn]
	seen := false
	for i, stmt := range fn.Body {
		if ir.Any(stmt, func(n ir.Node) bool {
			target := directTarget(n)
			callee, ok := measures[target]
			if !ok {
				return false
			}
			call := n.(*ir.CallExpr)
			// No recursive edge may precede the base-case return.
			if i == 0 || len(call.Args) <= callee.index || len(call.Init()) != 0 || call.GoDefer {
				return true
			}
			seen = true
			switch idx.change(fn, m, call.Args[callee.index]) {
			case unknownChange:
				return true
			case nonincreasing:
				level[fn] = append(level[fn], target)
			}
			return false
		}) {
			return false
		}
	}
	return seen
}

// All edges are nonincreasing. Removing the strictly decreasing
// edges must leave a DAG, or an entire cycle could make no progress.
func acyclicCalls(level map[*ir.Func][]*ir.Func) bool {
	incoming := make(map[*ir.Func]int)
	for _, calls := range level {
		for _, fn := range calls {
			incoming[fn]++
		}
	}
	var ready []*ir.Func
	for fn := range level {
		if incoming[fn] == 0 {
			ready = append(ready, fn)
		}
	}
	for len(ready) > 0 {
		fn := ready[len(ready)-1]
		ready = ready[:len(ready)-1]
		for _, target := range level[fn] {
			incoming[target]--
			if incoming[target] == 0 {
				delete(incoming, target)
				ready = append(ready, target)
			}
		}
	}
	return len(incoming) == 0
}

// The caller already reserved room for the current activation. A base
// case that returns immediately needs no space for a successor. Inspect
// the final IR so cleanup, result conversions and hidden calls cannot
// run ahead of the first stack check. Keep the entry check for every
// form other than returning constants and unmodified scalar arguments.
func skipLeafCheck(fn *ir.Func) bool {
	if p := measureOf(fn).param; p == nil || !p.Type().IsInteger() {
		return false
	}
	first := fn.Body[0].(*ir.IfStmt)
	if len(first.Body) != 1 {
		return false
	}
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
