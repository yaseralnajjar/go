// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// A lifted defer can introduce an address for a scalar and remove
// the address of a pointer slot. Neither change should affect which
// earlier writes are visible when a later assignment operand fails.
//
// Match escape.flowClosure for scalar and pointer captures. In straight
// line code, assignments before the first capture do not force a shared
// slot. A subsequent write in either the host or a closure does.
func assignmentCaptures(funcs []*ir.Func) map[*ir.Name]bool {
	var hosts map[*ir.Func]bool
	for _, fn := range funcs {
		if fn.ClosureParent != nil && len(fn.ClosureVars) != 0 {
			if hosts == nil {
				hosts = make(map[*ir.Func]bool)
			}
			hosts[fn.ClosureParent] = true
		}
	}
	if len(hosts) == 0 {
		return nil
	}
	shared := make(map[*ir.Name]bool)
	for host := range hosts {
		var visit func(ir.Node) bool
		visit = func(n ir.Node) bool {
			if lit, ok := n.(*ir.ClosureExpr); ok {
				for _, v := range lit.Func.ClosureVars {
					x := v.Canonical()
					if x.Curfn == host && (scalar(x.Type()) || pointer(x.Type())) {
						shared[x] = shared[x] || x.Addrtaken() || x.Class == ir.PPARAMOUT
					}
				}
				ir.Visit(lit.Func, func(op ir.Node) {
					directWrites(op, func(v *ir.Name) {
						x := v.Canonical()
						if _, ok := shared[x]; ok {
							shared[x] = true
						}
					})
				})
			}
			ir.DoChildren(n, visit)
			directWrites(n, func(x *ir.Name) {
				if _, ok := shared[x]; ok && x.Defn != n {
					shared[x] = true
				}
			})
			return false
		}
		visit(host)
	}
	return shared
}
