// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"iter"

	"cmd/compile/internal/ir"
)

// A guard can narrow a binding's scope only if all uses are accounted
// for. Include hidden operands and count a capture at the closure
// expression, even if its body will be checked separately.
func referencedBindings(stmt ir.Node) iter.Seq[*ir.Name] {
	return func(yield func(*ir.Name) bool) {
		var visit func(ir.Node) bool
		visit = func(n ir.Node) bool {
			switch v := n.(type) {
			case *ir.Name:
				if !yield(v) {
					return true
				}
			case *ir.ClosureExpr:
				for _, x := range v.Func.ClosureVars {
					if !yield(x.Canonical()) {
						return true
					}
				}
			}
			return ir.DoChildrenWithHidden(n, visit)
		}
		visit(stmt)
	}
}
