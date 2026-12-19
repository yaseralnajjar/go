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

// Field numbers, unlike byte offsets, are available while decoding a
// type's export record. Only the caller needs the final layout.
func receiverFieldCount(fn *ir.Func) int {
	r := fn.Type().Recv()
	if r != nil && r.Type.IsPtr() && r.Type.Elem().IsStruct() && supportedMethod(fn) {
		return r.Type.Elem().NumFields()
	}
	return 0
}

// receiverFields finds the fields that a method can access through its
// receiver before rewriting any calls. Every occurrence must start a direct
// field projection. A whole-object use, including forwarding the receiver,
// conservatively borrows every field. The write effect is still inferred
// separately over the call graph.
func receiverFields(fn *ir.Func, count int) []byte {
	r := fn.Type().Recv()
	p, _ := r.Nname.(*ir.Name)
	fields := r.Type.Elem().Fields()
	index := make(map[*types.Field]int, count)
	for i, f := range fields {
		index[f] = i
	}
	mask := make([]byte, (count+7)/8)
	var unknown func(ir.Node) bool
	unknown = func(n ir.Node) bool {
		switch x := n.(type) {
		case *ir.Name:
			return x == p
		case *ir.ClosureExpr, *ir.InlinedCallExpr:
			return true
		case *ir.SelectorExpr:
			if len(x.Init()) != 0 {
				return true
			}
			base := x.X
			if x.Op() == ir.ODOT {
				if deref, ok := base.(*ir.StarExpr); ok && len(deref.Init()) == 0 {
					base = deref.X
				}
			}
			if (x.Op() == ir.ODOTPTR || x.Op() == ir.ODOT) && base == p {
				i, ok := index[x.Selection]
				if !ok {
					return true
				}
				mask[i/8] |= 1 << uint(i%8)
				return false
			}
		}
		return ir.DoChildrenWithHidden(n, unknown)
	}
	if p == nil || ir.IsBlank(p) || slices.ContainsFunc(fn.Body, unknown) || allZero(mask) {
		for i := range fields {
			mask[i/8] |= 1 << uint(i%8)
		}
	}
	return mask
}

func allZero(bits []byte) bool {
	for _, b := range bits {
		if b != 0 {
			return false
		}
	}
	return true
}

// During liveness analysis every occurrence of x shares the same IR
// name. If it is also passed as an ordinary argument, the receiver proof
// alone cannot bound all of its uses in that call.
func receiverAccess(x *ir.Name, parent ir.Node) []byte {
	call, ok := parent.(*ir.CallExpr)
	if !ok || call.Op() != ir.OCALLFUNC || call.Fun.Op() != ir.OMETHEXPR || len(call.Args) == 0 || call.Args[0] != x ||
		len(call.Init()) != 0 || call.GoDefer || call.DeferAt != nil || call.RType != nil || len(call.KeepAlive) != 0 || slices.Contains(call.Args[1:], ir.Node(x)) {
		return nil
	}
	target := ir.MethodExprName(call.Fun)
	if target == nil || target.Func == nil {
		return nil
	}
	r := target.Func.Type().Recv()
	if r == nil || !types.Identical(x.Type(), r.Type) {
		return nil
	}
	return typecheck.Target.OwnershipSummaries[target.Func].ReceiverFields
}

// There is at most one receiver per call. Keep the field set compact
// instead of creating an argument for each field and comparing all pairs.
func (a argument) intersects(b argument) bool {
	if len(a.fields) == 0 {
		a, b = b, a
	}
	return a.loan.overlapsFields(b.loan, a.at, a.fields) && !a.cells.disjoint(b.cells)
}

// A method's field numbers are relative to the receiver, which may
// start inside a larger object. An uncertain index or a pointer relayed
// through a call does not establish a single receiver address.
func (a loan) overlapsFields(b loan, recv ir.Node, fields []byte) bool {
	if !a.overlaps(b) {
		return false
	}
	if len(fields) == 0 || a.ranged || a.viaRelay || a.lo < 0 || a.hi < 0 || b.hi < 0 || recv == nil || !recv.Type().IsPtr() {
		return true
	}
	t := recv.Type().Elem()
	if !t.IsStruct() || t.Size() != a.hi-a.lo || len(fields) != (t.NumFields()+7)/8 || allZero(fields) {
		return true
	}
	for i, f := range t.Fields() {
		if !readsParam(fields, i) {
			continue
		}
		start := a.lo + f.Offset
		width := f.Type.Size()
		if width == 0 || start < b.hi && b.lo < start+width {
			return true
		}
	}
	return false
}
