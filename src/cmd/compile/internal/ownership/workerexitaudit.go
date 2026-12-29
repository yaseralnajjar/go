// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Check the rewritten graph before handing its returns to the normal
// cleanup pass. Every original site must still be present exactly once
// in its own frame. No caller can discard or invert an exit result.
type exitProof map[ir.Node]exitEdge

type exitEdge struct {
	caller *ir.Func
	call   *ir.CallExpr
}

func (proof exitProof) verify(funcs []*ir.Func, helper map[*ir.Func]bool) bool {
	seen := make(map[ir.Node]bool)
	for _, fn := range funcs {
		var invalid func(ir.Node, ir.Node, ir.Node) bool
		invalid = func(n, parent, outer ir.Node) bool {
			if edge, ok := proof[n]; ok {
				if seen[n] || edge.caller != fn || !edge.valid(n, helper) {
					return true
				}
				seen[n] = true
			}
			if name, ok := n.(*ir.Name); ok && name.Class == ir.PFUNC {
				if helper[name.Func] {
					edge, ok := proof[outer]
					return !ok || parent != edge.call || name != name.Func.Nname || edge.call.Fun != name
				}
				return runtimeExit(name)
			}
			if ret, ok := n.(*ir.ReturnStmt); ok && helper[fn] {
				// Only an original exit or the true arm of a checked call
				// can return true. A plain return must continue the caller.
				if !exitResult(ret, seen[n] || seen[parent]) {
					return true
				}
			}
			return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return invalid(child, n, parent) })
		}
		for _, stmt := range fn.Body {
			if invalid(stmt, fn, nil) {
				return false
			}
		}
	}
	return len(seen) == len(proof)
}

func (edge exitEdge) valid(n ir.Node, helper map[*ir.Func]bool) bool {
	target := directTarget(edge.call)
	if target == nil || len(n.Init()) != 0 {
		return false
	}
	if helper[target] {
		guard, ok := n.(*ir.IfStmt)
		if !ok || len(guard.Body) != 1 || len(guard.Else) != 0 || guard.Cond != edge.call || edge.call.GoDefer ||
			len(edge.call.Init()) != 0 || edge.call.Type() != types.Types[types.TBOOL] {
			return false
		}
		n = guard.Body[0]
	} else if !runtimeExit(target.Nname) {
		return false
	}
	ret, ok := n.(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 {
		return false
	}
	if helper[edge.caller] {
		return exitResult(ret, true)
	}
	return len(ret.Results) == 0
}

func exitResult(ret *ir.ReturnStmt, want bool) bool {
	return len(ret.Results) == 1 && exitFlag(ret.Results[0], want)
}

func exitFlag(x ir.Node, want bool) bool {
	return len(x.Init()) == 0 && ir.IsConst(x, constant.Bool) && ir.BoolVal(x) == want
}

func runtimeExit(name *ir.Name) bool {
	sym := name.Sym()
	return sym != nil && sym.Pkg != nil && sym.Pkg.Path == "runtime" && sym.Name == "Goexit"
}
