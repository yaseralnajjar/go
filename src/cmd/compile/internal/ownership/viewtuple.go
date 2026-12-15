// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"slices"
)

// A tuple contains one or two slice views followed by a boolean status.
// A dynamic view contract on this signature applies to every slice. It
// grants no lower bound on length and no disjointness between the views.
func sliceTupleType(sig *types.Type) bool {
	count := sig.NumResults()
	if count < 2 || count > 3 || !view(sig.Result(0).Type) {
		return false
	}
	for i, f := range sig.Results() {
		want := sig.Result(0).Type
		if i == count-1 {
			want = types.Types[types.TBOOL]
		}
		if f.Sym != nil || !types.Identical(f.Type, want) {
			return false
		}
	}
	return true
}

// Source inference establishes provenance. The post-escape audit also
// requires the checked bound on each direct projection.
func viewResults(fn *ir.Func, ret *ir.ReturnStmt, first *ir.Name, lowered bool) bool {
	if len(ret.Results) != fn.Type().NumResults() {
		return false
	}
	if call, _ := forwardTuple(fn, ret); call != nil {
		return viewSource(call) == first
	}
	if len(ret.Init()) != 0 {
		return false
	}
	for i, v := range ret.Results {
		if !fn.Type().Result(i).Type.IsSlice() {
			if !types.Identical(v.Type(), types.Types[types.TBOOL]) {
				return false
			}
			continue
		}
		if !viewOf(v, first) {
			return false
		}
		if s, ok := v.(*ir.SliceExpr); ok && lowered && !s.Bounded() {
			return false
		}
	}
	return true
}

// Reuse noder's single evaluation of the call. Each destination must be
// fresh. The tuple temporaries themselves are checked by checkResultTemps.
func viewTuple(as *ir.AssignListStmt) *ir.CallExpr {
	if as == nil || !as.Def || as.Op() != ir.OAS2 || len(as.Lhs) < 2 || len(as.Lhs) > 3 || len(as.Rhs) != len(as.Lhs) {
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
	if fn.Type().NumResults() != len(as.Lhs) || !sliceTupleType(fn.Type()) ||
		!typecheck.Target.OwnershipSummaries[fn].View.Dynamic {
		return nil
	}
	for _, dst := range as.Lhs[:len(as.Lhs)-1] {
		if ir.IsBlank(dst) {
			continue
		}
		p, ok := dst.(*ir.Name)
		if !ok || p.Class != ir.PAUTO || p.Defn != as || p.IsClosureVar() || p.AutoTemp() || p.Addrtaken() || !view(p.Type()) {
			return nil
		}
	}
	return call
}

// Bind both headers to the whole source interval. An empty or nil result
// still carries this conservative dependency. A frame allocation can
// supply the storage only while its original header remains intact.
func (c *checker) bindViewTuple(as *ir.AssignListStmt, call *ir.CallExpr) bool {
	x := viewSource(call)
	root := c.borrowRoots[x]
	if root == nil {
		root = x
	}
	if root == nil || c.live[root] == 0 || !stableViewRoot(root, c.frame[root] != nil) {
		reject(as, "returned slice views require a stable source buffer")
		return false
	}
	proof := ir.OwnershipViewCall{Tuple: as, Source: x}
	for i, dst := range as.Lhs[:len(as.Lhs)-1] {
		if ir.IsBlank(dst) {
			continue
		}
		p := dst.(*ir.Name)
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
	switch as := x.Defn.(type) {
	case *ir.AssignStmt:
		if dst, parent := frameViewBinding(as); dst == x {
			return parent
		}
	case *ir.AssignListStmt:
		if call := viewTuple(as); call != nil && slices.Contains(as.Lhs[:len(as.Lhs)-1], ir.Node(x)) {
			return viewSource(call)
		}
	}
	return nil
}

// Short declarations must lead to an earlier binding, never a cycle.
func (a *fixedAudit) stableTupleSource(fn *ir.Func, x *ir.Name) bool {
	for remaining := len(fn.Dcl); remaining > 0 && x != nil && x.Curfn == fn; remaining-- {
		parent := viewParent(x)
		if parent == nil {
			return stableViewRoot(x, a.owners[x].def != nil && a.defined[x])
		}
		if x.Esc() == ir.EscHeap || ir.Reassigned(x) {
			return false
		}
		x = parent
	}
	return false
}

func stableViewRoot(x *ir.Name, owned bool) bool {
	if owned {
		return !x.Addrtaken() && !ir.Reassigned(x)
	}
	return borrowedSliceParam(x) || stackSliceDef(x) != nil
}

func (a *fixedAudit) validViewTuple(proof ir.OwnershipViewCall, call *ir.CallExpr, parent ir.Node) bool {
	as, x := proof.Tuple, proof.Source
	if proof.Def != nil || proof.Destination != nil || proof.Return != nil || viewTuple(as) != call ||
		a.tuple != as || !a.stableTupleSource(proof.Caller, x) {
		return false
	}
	inner := resultCallInit(as.Rhs[0])
	if parent != inner || !viewTemps(proof.Caller, proof.Callee.Type(), inner, as.Rhs) {
		return false
	}
	var outputs [2]*ir.Name
	for i, dst := range as.Lhs[:len(as.Lhs)-1] {
		if ir.IsBlank(dst) {
			continue
		}
		p := dst.(*ir.Name)
		if p.Curfn != proof.Caller || p.Esc() == ir.EscHeap {
			return false
		}
		outputs[i] = p
	}
	return outputs == proof.Outputs
}

// Reconstruct the result-to-temporary correspondence independently of
// checkResultTemps. No declaration, conversion or use may be substituted.
func viewTemps(fn *ir.Func, sig *types.Type, inner *ir.AssignListStmt, values ir.Nodes) bool {
	if len(inner.Lhs) != len(values) || len(inner.Init()) != len(values) || sig.NumResults() != len(values) {
		return false
	}
	for i, v := range values {
		if i == 0 && inner.Def {
			conv, ok := v.(*ir.ConvExpr)
			if !ok || conv.Op() != ir.OCONVNOP || conv.Type() != conv.X.Type() || resultCallInit(conv) != inner {
				return false
			}
			v = conv.X
		}
		tmp, ok := v.(*ir.Name)
		if !ok || tmp != inner.Lhs[i] || tmp.Curfn != fn || !tmp.AutoTemp() || tmp.Class != ir.PAUTO ||
			tmp.Addrtaken() || tmp.Esc() == ir.EscHeap || !types.Identical(tmp.Type(), sig.Result(i).Type) {
			return false
		}
		decl, ok := inner.Init()[i].(*ir.Decl)
		if !ok || decl.X != tmp || len(decl.Init()) != 0 || slices.Contains(inner.Lhs[:i], v) ||
			inner.Def && tmp.Defn != inner || !inner.Def && tmp.Defn != nil {
			return false
		}
	}
	return true
}

// A direct return must forward every result of one checked call in
// order. Instantiation wrappers put the call on the return itself.
// An ordinary return uses the first operand's Init.
func forwardTuple(fn *ir.Func, ret *ir.ReturnStmt) (*ir.CallExpr, *ir.AssignListStmt) {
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
	if !ok || call.GoDefer || call.IsDDD || viewSource(call) == nil {
		return nil, nil
	}
	target := directTarget(call)
	if !typecheck.Target.OwnershipSummaries[target].View.Dynamic || !sliceTupleType(target.Type()) ||
		!viewTemps(fn, target.Type(), inner, values) {
		return nil, nil
	}
	for i, r := range fn.Type().Results() {
		if !types.Identical(r.Type, target.Type().Result(i).Type) {
			return nil, nil
		}
	}
	return call, inner
}
