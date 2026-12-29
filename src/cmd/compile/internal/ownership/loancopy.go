// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// A direct copy of a selected borrow has one definition. Its parent
// may have several. Check the copy against the parent, then check every
// use through the copy against the parent's possible sources. In
// particular, rebinding the parent must not hide an outstanding loan.
type loanTree map[*ir.Name]loanBranch

// Number copies in preorder. Every subtree occupies one interval,
// including its root. A chain of n copies needs O(n) storage.
type loanBranch struct {
	first, end int
}

func (tree loanTree) includes(x, y *ir.Name) bool {
	if x == y {
		return true
	}
	if tree == nil {
		return false
	}
	branch := tree[x]
	other, ok := tree[y]
	return ok && branch.first <= other.first && other.first < branch.end
}

// Each copy inherits all of the selector's possible cleanup roots.
// Preserve the intermediate edges for conflict checks.
func buildLoanTree(plans map[*ir.Name]*joinedLoan) (loanTree, bool) {
	var children map[*ir.Name][]*ir.Name
	pending := 0
	for x, plan := range plans {
		parent := plan.parent
		if parent == nil {
			continue
		}
		as := plan.decl
		if plans[parent] == nil || plans[parent].packet != nil || as == nil || as.X != x || copySource(as.Y) != parent || x.Defn != as ||
			!as.Def || len(plan.sources) != 1 || plan.sources[as] != whole(parent) {
			return nil, false
		}
		if children == nil {
			children = make(map[*ir.Name][]*ir.Name)
		}
		children[parent] = append(children[parent], x)
		pending++
	}
	if pending == 0 {
		return nil, true
	}
	tree := make(loanTree)
	var stack []*ir.Name
	for root := range children {
		if plans[root].parent != nil {
			continue
		}
		roots := plans[root].roots
		stack = append(stack, root)
		for len(stack) > 0 {
			x := stack[len(stack)-1]
			if branch, seen := tree[x]; seen {
				branch.end = len(tree)
				tree[x] = branch
				stack = stack[:len(stack)-1]
				continue
			}
			if x != root {
				pending--
				plans[x].roots = roots
			}
			tree[x] = loanBranch{first: len(tree)}
			stack = append(stack, children[x]...)
		}
	}
	return tree, pending == 0 // cycles have no root
}

// A saved slice is a copy of a header with new endpoints. Borrow the
// entire parent conservatively. Its length proof is separate from the
// lifetime proof and must use the resulting view's own coordinates.
func copySource(v ir.Node) *ir.Name {
	if s, ok := v.(*ir.SliceExpr); ok {
		if s.Op() != ir.OSLICE && s.Op() != ir.OSLICE3 || len(s.Init()) != 0 {
			return nil
		}
		for _, n := range [...]ir.Node{s.Low, s.High, s.Max} {
			if n != nil && (len(n.Init()) != 0 || n.Op() != ir.OLITERAL && n.Op() != ir.ONAME) {
				return nil
			}
		}
		v = s.X
	}
	x, _ := v.(*ir.Name)
	return x
}

// Remember the exact coordinates whose bounds the checker proved.
// Copying a slice node itself would retain mutable endpoint fields.
type loanWindow struct {
	op             ir.Op
	low, high, max ir.Node
}

func savedWindow(s *ir.SliceExpr) loanWindow {
	return loanWindow{s.Op(), s.Low, s.High, s.Max}
}

func (plan *joinedLoan) validWindow(v ir.Node) bool {
	s, ok := v.(*ir.SliceExpr)
	if !ok {
		return plan.window == nil
	}
	return plan.window != nil && *plan.window == savedWindow(s) && s.Bounded()
}
