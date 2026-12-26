// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// A nodeWalk reuses one callback for a traversal. Passing a closure
// that captures the parent to DoChildrenWithHidden at each node would
// allocate even at leaves. Save the ancestors on the recursion stack
// instead. The visitor calls children to descend and returns true to
// stop. A walk belongs to one pass over one function.
type nodeWalk struct {
	visit                func(ir.Node) bool
	parent, grand, outer ir.Node
}

func (w *nodeWalk) children(n ir.Node) bool {
	parent, grand, outer := w.parent, w.grand, w.outer
	w.parent, w.grand, w.outer = n, parent, grand
	stop := ir.DoChildrenWithHidden(n, w.visit)
	w.parent, w.grand, w.outer = parent, grand, outer
	return stop
}

// The array base has already been accounted for. Visit only the
// subscript, preserving the context used to classify its accesses.
func (w *nodeWalk) subscript(idx *ir.IndexExpr, context ir.Node) bool {
	parent, grand, outer := w.parent, w.grand, w.outer
	w.parent, w.grand, w.outer = idx, context, nil
	stop := w.visit(idx.Index)
	w.parent, w.grand, w.outer = parent, grand, outer
	return stop
}

// anyWithHidden is like ir.Any for proofs that must account for
// compiler-generated operands as well as source expressions.
func anyWithHidden(n ir.Node, cond func(ir.Node) bool) bool {
	var visit func(ir.Node) bool
	visit = func(v ir.Node) bool { return cond(v) || ir.DoChildrenWithHidden(v, visit) }
	return n != nil && visit(n)
}
