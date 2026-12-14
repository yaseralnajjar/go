// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// workerIterations is shared by WaitGroup accounting and the capture
// layout. Preserve the original range statement so Go still copies an
// array and reads slice elements at the start of each iteration.
func workerIterations(r *ir.RangeStmt) int64 {
	if r.Label != nil || len(r.X.Init()) != 0 {
		return -1
	}
	if r.X.Type().IsInteger() && r.Value == nil {
		return bound(r.X, -1)
	}
	x, ok := r.X.(*ir.Name)
	if !ok || x.Class != ir.PAUTO || x.IsClosureVar() || x.AutoTemp() {
		return -1
	}
	t := x.Type()
	if !t.IsArray() && !t.IsSlice() || !scalar(t.Elem()) {
		return -1
	}
	if r.Value != nil && !ir.IsBlank(r.Value) {
		v, ok := r.Value.(*ir.Name)
		if !ok || !r.Def || v.Defn != r || v.Addrtaken() || v.IsClosureVar() {
			return -1
		}
	}
	if t.IsArray() {
		return t.NumElem()
	}
	// Use the initialized length, never the capacity or the current
	// number of distinct stores. No write may replace the slice header.
	as, ok := x.Defn.(*ir.AssignStmt)
	if !ok || as.X != x || !as.Def || ir.Reassigned(x) {
		return -1
	}
	return taskSliceLength(as.Y)
}

func taskSliceLength(n ir.Node) int64 {
	if n == nil || len(n.Init()) != 0 {
		return -1
	}
	switch n := n.(type) {
	case *ir.MakeExpr:
		if n.Op() == ir.OMAKESLICE && n.Len != nil && len(n.Len.Init()) == 0 &&
			(n.Cap == nil || len(n.Cap.Init()) == 0 && bound(n.Cap, -1) >= bound(n.Len, -1)) {
			return bound(n.Len, -1)
		}
	case *ir.CompLitExpr:
		if n.Op() == ir.OSLICELIT && n.Prealloc == nil {
			return n.Len
		}
	}
	return -1
}
