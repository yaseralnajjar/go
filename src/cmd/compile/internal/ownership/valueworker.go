// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
)

// A function with no channel parameters has no signature-level evidence
// that its return ends a goroutine. Collect actual launch targets before
// inserting cancellation edges. An ordinary caller could otherwise keep
// running after a cancellation return intended for the scheduler.
func valueWorkers(pkg *ir.Package) map[*ir.Func]bool {
	if base.Ctxt.Pkgpath != "main" {
		return nil
	}
	var entries map[*ir.Func]bool
	for _, fn := range pkg.Funcs {
		ir.VisitList(fn.Body, func(n ir.Node) {
			launch, ok := n.(*ir.GoDeferStmt)
			if !ok || launch.Op() != ir.OGO {
				return
			}
			target := directTarget(launch.Call)
			if target == nil || !concreteBody(target) || target.Sym().Name == "main" || target.IsPackageInit() ||
				target.Sym().Linkname != "" || target.Type().IsVariadic() || target.Type().NumResults() != 0 {
				return
			}
			for _, f := range target.Type().Params() {
				if !ValueCapture(f.Type) {
					return
				}
			}
			if entries == nil {
				entries = make(map[*ir.Func]bool)
			}
			entries[target] = true
		})
	}
	if len(entries) == 0 {
		return nil
	}

	// Follow hidden operands as well. A nested call in a launch argument
	// is still an ordinary call, even if it names another worker.
	var walk nodeWalk
	walk.visit = func(n ir.Node) bool {
		if name, ok := n.(*ir.Name); ok {
			if name.Class == ir.PFUNC && entries[name.Func] {
				launch, ok := walk.grand.(*ir.GoDeferStmt)
				call, direct := walk.parent.(*ir.CallExpr)
				if !ok || launch.Op() != ir.OGO || !direct || launch.Call != call || call.Fun != name || directTarget(call) != name.Func {
					delete(entries, name.Func)
				}
			}
			return false
		}
		return walk.children(n)
	}
	for _, fn := range pkg.Funcs {
		for _, stmt := range fn.Body {
			walk.visit(stmt)
		}
	}
	return entries
}
