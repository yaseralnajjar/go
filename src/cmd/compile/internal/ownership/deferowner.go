// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// The explicit operands of a defer are snapshots. The body of a deferred
// literal instead reads captured variables when the call executes. Lift
// scalar slots and read-only pointer captures to leading arguments.
// Evaluate those arguments at each normal or exceptional exit.
func deferredOwners(funcs []*ir.Func, handlers recoverySites, late map[*ir.CallExpr]int) {
	for _, host := range funcs {
		if !concreteBody(host) {
			continue
		}
		for _, stmt := range host.Body {
			d, ok := stmt.(*ir.GoDeferStmt)
			if !ok || d.Op() != ir.ODEFER || d.DeferAt != nil || len(d.Init()) != 0 {
				continue
			}
			call, ok := d.Call.(*ir.CallExpr)
			if !ok || call.Op() != ir.OCALLFUNC || len(call.Init()) != 0 {
				continue
			}
			if handlers.source[d] {
				continue
			}
			lit, ok := call.Fun.(*ir.ClosureExpr)
			if !ok || len(lit.Init()) != 0 || lit.Func.ClosureParent != host {
				continue
			}
			args := ownerCaptures(host, lit.Func)
			if len(args) == 0 {
				continue
			}
			late[call] = len(args)
			liftCaptures(lit.Func)
			lit.SetType(lit.Func.Type())
			call.Fun = lit.Func.Nname
			call.Args = append(args, call.Args...)
		}
	}
}

func ownerCaptures(host, fn *ir.Func) ir.Nodes {
	if len(fn.ClosureVars) == 0 || fn.Type().NumResults() != 0 || fn.Type().IsVariadic() || fn.Type().HasShape() {
		return nil
	}
	borrowed := make(map[*ir.Name]bool)
	var args ir.Nodes
	for _, v := range fn.ClosureVars {
		x := v.Outer
		if x == nil || x.Curfn != host || x.AutoTemp() || !types.Identical(x.Type(), v.Type()) {
			return nil
		}
		switch {
		case scalar(x.Type()) && (x.Class == ir.PAUTO || x.Class == ir.PPARAM || x.Class == ir.PPARAMOUT):
			args = append(args, ir.NewAddrExpr(v.Pos(), x))
		case pointer(x.Type()) && x.Class == ir.PAUTO && !x.Addrtaken():
			borrowed[v] = true
			args = append(args, x)
		default:
			return nil
		}
	}
	if !readOnlyCaptures(fn, borrowed) {
		return nil
	}
	return args
}
