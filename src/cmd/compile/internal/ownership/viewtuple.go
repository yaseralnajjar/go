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

// A dynamic slice contract covers every slice result. Plain values
// can appear in any position because they carry no storage. All the
// headers borrow the same root, without any promise of disjointness.
func sliceResultType(fields []*types.Field) *types.Type {
	var result *types.Type
	for _, f := range fields {
		// Names do not change a borrow. The body must prove that the
		// result slots are only set by explicit return operands.
		if (f.Sym != nil) != (fields[0].Sym != nil) {
			return nil
		}
		if !f.Type.IsSlice() {
			if !plainResult(f.Type) {
				return nil
			}
			continue
		}
		if !view(f.Type) || result != nil && !types.Identical(f.Type, result) {
			return nil
		}
		result = f.Type
	}
	return result
}

// A named slice result starts as nil and can otherwise acquire storage
// from assignments or a deferred call. Only an explicit return can
// establish a view. Check hidden operands as well as visible reads and
// stores, both before lowering and again after escape analysis.
func explicitViewResults(fn *ir.Func) bool {
	return explicitHeaderResults(fn, fn.Type().Results(), (*types.Type).IsSlice)
}

// A deferred write or a bare return could substitute a different
// header. Check the result slots as well as the return operands.
func explicitHeaderResults(fn *ir.Func, fields []*types.Field, header func(*types.Type) bool) bool {
	var named ir.NameSet
	for _, f := range fields {
		if f.Sym == nil || !header(f.Type) {
			continue
		}
		x, ok := f.Nname.(*ir.Name)
		if !ok || x.Class != ir.PPARAMOUT || x.Curfn != fn || x.Addrtaken() || x.Esc() == ir.EscHeap {
			return false
		}
		named.Add(x)
	}
	if len(named) == 0 {
		return true
	}
	var usesResult func(ir.Node) bool
	usesResult = func(n ir.Node) bool {
		if x, ok := n.(*ir.Name); ok {
			return named.Has(x)
		}
		return ir.DoChildrenWithHidden(n, usesResult)
	}
	for _, stmt := range fn.Body {
		if usesResult(stmt) {
			return false
		}
	}
	return true
}

// A checked error contributes two static strings after lowering.
// They are never candidates for a borrow from a slice input.
func viewOutput(fn *ir.Func) *types.Type {
	if typecheck.Target != nil && typecheck.Target.OwnershipSummaries[fn].ErrorResult {
		return errorViewType(fn.Type(), true)
	}
	return sliceResultType(fn.Type().Results())
}

// Source inference establishes provenance. The post-escape audit also
// requires the checked bound on each direct projection.
func viewResults(fn *ir.Func, ret *ir.ReturnStmt, defs viewDefinitions) (*ir.Name, bool) {
	if len(ret.Results) != fn.Type().NumResults() {
		return nil, false
	}
	if call, _ := forwardTuple(fn, ret); call != nil {
		x := defs.source(fn, viewSource(call))
		return x, x != nil
	}
	if len(ret.Init()) != 0 {
		return nil, false
	}
	var origins viewOrigins
	for i, v := range ret.Results {
		t := fn.Type().Result(i).Type
		if t.IsString() && i >= len(ret.Results)-2 && typecheck.Target != nil && typecheck.Target.OwnershipSummaries[fn].ErrorResult {
			// Error lowering emits untyped literals for static tags.
			if v.Type() != types.Types[types.TSTRING] && (v.Op() != ir.OLITERAL || v.Type() != types.UntypedString) {
				return nil, false
			}
			continue
		}
		if !types.Identical(v.Type(), t) {
			return nil, false
		}
		if !t.IsSlice() && !t.IsString() {
			if !plainResult(t) {
				return nil, false
			}
			continue
		}
		if t.IsString() {
			if ir.IsNil(v) {
				return nil, false
			}
			if emptyView(v) {
				continue
			}
		}
		x, ok := defs.origin(fn, v)
		if !ok || !origins.add(x) {
			return nil, false
		}
		if s, ok := v.(*ir.SliceExpr); ok && defs != nil && !s.Bounded() {
			return nil, false
		}
	}
	return origins.root, true
}

// Reuse noder's single evaluation of the call. Each slice destination must be
// fresh. The tuple temporaries themselves are checked by checkResultTemps.
func viewTuple(as *ir.AssignListStmt) *ir.CallExpr {
	if as == nil || !as.Def || as.Op() != ir.OAS2 || len(as.Lhs) < 2 || len(as.Rhs) != len(as.Lhs) {
		return nil
	}
	inner := resultCallInit(as.Rhs[0])
	if inner == nil || !inner.Def || len(inner.Rhs) != 1 {
		return nil
	}
	call, ok := inner.Rhs[0].(*ir.CallExpr)
	if !ok || call.GoDefer || viewSource(call) == nil {
		return nil
	}
	fn := directTarget(call)
	if fn.Type().NumResults() != len(as.Lhs) || viewOutput(fn) == nil ||
		!typecheck.Target.OwnershipSummaries[fn].View.Dynamic {
		return nil
	}
	for i, dst := range as.Lhs {
		if ir.IsBlank(dst) {
			continue
		}
		t := fn.Type().Result(i).Type
		if !types.Identical(dst.Type(), t) {
			return nil
		}
		if !t.IsSlice() {
			continue
		}
		p, ok := dst.(*ir.Name)
		if !ok || p.Class != ir.PAUTO || p.Defn != as || p.IsClosureVar() || p.AutoTemp() || p.Addrtaken() || !view(p.Type()) {
			return nil
		}
	}
	return call
}

// tupleView returns the local header at a checked destination.
func tupleView(dst ir.Node) *ir.Name {
	if ir.IsBlank(dst) || !dst.Type().IsSlice() {
		return nil
	}
	return dst.(*ir.Name)
}

// Bind all headers to the whole source interval. An empty or nil result
// still carries this conservative dependency. A frame allocation can
// supply the storage only while its original header remains intact.
func (c *checker) bindViewTuple(as *ir.AssignListStmt, call *ir.CallExpr) bool {
	x := viewSource(call)
	root := c.borrowRoots[x]
	if root == nil {
		root = x
	}
	if root == nil || c.live[root] == 0 || !stableViewRoot(root, c.frame[root] != nil, false) {
		reject(as, "returned slice views require a stable source buffer")
		return false
	}
	proof := ir.OwnershipViewCall{Tuple: as, Source: x, Outputs: make([]*ir.Name, len(as.Lhs))}
	for i, dst := range as.Lhs {
		p := tupleView(dst)
		if p == nil {
			continue
		}
		if c.live[p] != 0 || c.reborrows[p] != whole(root).unknown() {
			reject(dst, "invalid use of returned slice view")
			return false
		}
		proof.Outputs[i] = p
		c.borrowRoots[p] = root
		c.bindings = append(c.bindings, p)
		c.setExtent(p, extent{})
	}
	c.recordViewCall(call, proof)
	return true
}

// Reconstruct the immediate source without the checker's loan map.
// Either a single projection or another tuple can supply a named view.
func viewParent(x *ir.Name) *ir.Name {
	if x.Type().IsString() {
		return stringViewParent(x)
	}
	switch as := x.Defn.(type) {
	case *ir.AssignStmt:
		if dst, parent := frameViewBinding(as); dst == x {
			return parent
		}
	case *ir.AssignListStmt:
		if call := viewTuple(as); call != nil && x.Type().IsSlice() && slices.Contains(as.Lhs, ir.Node(x)) {
			return viewSource(call)
		}
	}
	return nil
}

// During the final audit only definitions already seen in the function
// body can supply a returned view. Before lowering, the checker proves
// each projection as it visits the body.
type viewDefinitions map[ir.Node]bool

func stableViewSource(fn *ir.Func, x *ir.Name) *ir.Name {
	return viewDefinitions(nil).source(fn, x)
}

// source follows header copies and checked cursors back to storage.
// Callers decide which roots may outlive the use. Each short declaration
// must lead to an earlier binding, so a cycle has no valid source.
func (defs viewDefinitions) source(fn *ir.Func, x *ir.Name) *ir.Name {
	var writes *ir.ReassignOracle
	for remaining := len(fn.Dcl); remaining >= 0 && x != nil && x.Curfn == fn; remaining-- {
		parent := viewParent(x)
		if parent == nil {
			return x
		}
		if defs != nil && !defs[x.Defn] {
			return nil
		}
		if writes == nil {
			writes = new(ir.ReassignOracle)
			writes.Init(fn)
		}
		if x.Esc() == ir.EscHeap || writes.Reassigned(x) && !preservesStorage(x, defs != nil) {
			return nil
		}
		x = parent
	}
	return nil
}

func stableViewRoot(x *ir.Name, owned, lowered bool) bool {
	if owned {
		return !x.Addrtaken() && !ir.Reassigned(x)
	}
	return borrowedStorage(x, lowered) || immutableSliceDef(x) != nil
}

func (a *fixedAudit) validViewTuple(proof ir.OwnershipViewCall, call *ir.CallExpr, parent ir.Node) bool {
	as, x := proof.Tuple, proof.Source
	if proof.Def != nil || proof.Destination != nil || proof.Return != nil || viewTuple(as) != call ||
		a.tuple != as {
		return false
	}
	root := stableViewSource(proof.Caller, x)
	if root == nil || !stableViewRoot(root, a.owners[root].def != nil && a.defined[root], true) {
		return false
	}
	inner := resultCallInit(as.Rhs[0])
	if parent != inner || !verifiedAssignmentTemps(proof.Caller, proof.Callee.Type(), inner, as) {
		return false
	}
	if len(proof.Outputs) != len(as.Lhs) {
		return false
	}
	for i, dst := range as.Lhs {
		p := tupleView(dst)
		if p != proof.Outputs[i] || p != nil && (p.Curfn != proof.Caller || p.Esc() == ir.EscHeap) {
			return false
		}
	}
	return true
}

// A direct return must forward every result of one checked call in
// order. Instantiation wrappers put the call on the return itself.
// An ordinary return uses the first operand's Init.
func forwardTuple(fn *ir.Func, ret *ir.ReturnStmt) (*ir.CallExpr, *ir.AssignListStmt) {
	call, inner := returnedCall(fn, ret)
	if call == nil || viewSource(call) == nil {
		return nil, nil
	}
	target := directTarget(call)
	if !typecheck.Target.OwnershipSummaries[target].View.Dynamic || viewOutput(target) == nil {
		return nil, nil
	}
	return call, inner
}

// The result-to-temporary correspondence is the same for a returned
// view and a fresh owner. Their lifetime requirements are independent.
func returnedCall(fn *ir.Func, ret *ir.ReturnStmt) (*ir.CallExpr, *ir.AssignListStmt) {
	values := ret.Results
	if len(values) < 2 || len(values) != fn.Type().NumResults() {
		return nil, nil
	}
	holder := values[0]
	if fn.Wrapper() {
		holder = ret
	} else if len(ret.Init()) != 0 {
		return nil, nil
	}
	inner := resultCallInit(holder)
	if inner == nil || inner.Def == fn.Wrapper() || len(inner.Rhs) != 1 {
		return nil, nil
	}
	call, ok := inner.Rhs[0].(*ir.CallExpr)
	if !ok || call.GoDefer || call.IsDDD {
		return nil, nil
	}
	target := directTarget(call)
	if target == nil || !verifiedResultTemps(fn, target.Type(), inner, values) {
		return nil, nil
	}
	for i, r := range fn.Type().Results() {
		if !types.Identical(r.Type, target.Type().Result(i).Type) {
			return nil, nil
		}
	}
	return call, inner
}
