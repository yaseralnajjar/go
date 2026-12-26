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

// firstBindingTests matches a declaration to the first statement that
// mentions either result. A prior use, including a write to the status,
// rules out a later guard. A single-result lookup has no status name.
func firstBindingTests(body ir.Nodes, results func(ir.Node) (*ir.Name, *ir.Name)) map[int]int {
	type binding struct {
		index         int
		value, status *ir.Name
	}
	var pending map[*ir.Name]binding
	var tests map[int]int
	for i, stmt := range body {
		if len(pending) != 0 {
			for x := range referencedBindings(stmt) {
				b, ok := pending[x]
				if !ok {
					continue
				}
				delete(pending, b.value)
				delete(pending, b.status)
				if stmt.Op() == ir.OIF {
					if tests == nil {
						tests = make(map[int]int)
					}
					tests[b.index] = i
				}
				if len(pending) == 0 {
					break
				}
			}
		}
		v, status := results(stmt)
		if v == nil {
			continue
		}
		if pending == nil {
			pending = make(map[*ir.Name]binding)
		}
		b := binding{i, v, status}
		pending[v] = b
		if status != nil {
			pending[status] = b
		}
	}
	return tests
}

// The first use may have changed during lowering. Recheck it in the
// actual block before associating any statement with a status test.
func (c *checker) bindingTests(body ir.Nodes) map[int]int {
	var guards entryGuards
	if c.ownerSlots != nil {
		guards = c.ownerSlots.guards
	}
	if guards == nil && len(c.shared) == 0 && len(c.workers.channels) == 0 {
		return nil
	}
	return firstBindingTests(body, func(n ir.Node) (*ir.Name, *ir.Name) {
		if guards[n] != nil {
			return entryResults(n)
		}
		return receiveResults(n)
	})
}
