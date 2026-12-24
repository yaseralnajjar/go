// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A scalar query on a split record can occur inside a larger expression.
// The body verifier has already checked every field and operation. Only
// admit a single return without calls or slice bounds that could fault.
func recordQuery(fn *ir.Func) ir.Node {
	params := fn.Type().RecvParams()
	if len(params) != 1 || !recordReceiver(params[0].Type) || len(fn.Body) != 1 || fn.Type().NumResults() != 1 ||
		!scalar(fn.Type().Result(0).Type) || fn.Type().Result(0).Sym != nil {
		return nil
	}
	ret, ok := fn.Body[0].(*ir.ReturnStmt)
	if !ok || len(ret.Results) != 1 || ir.Any(ret, func(n ir.Node) bool {
		switch n.(type) {
		case *ir.CallExpr, *ir.SliceExpr:
			return true
		}
		return false
	}) {
		return nil
	}
	for _, f := range params[0].Type.Elem().Fields() {
		if interfaceParameterType(f.Type) {
			return ret.Results[0]
		}
	}
	return nil
}

// Keep reads at the original expression, including in a short-circuit
// condition. Replacing a call with a load could move it across another
// call or receive. Only rewrite groups without competing effects.
func (methods recordMethods) projectReads(fn *ir.Func, resolve func(ir.Node) *ir.Name, budget *int) {
	query := func(call *ir.CallExpr) ir.Node {
		if !directErrorCall(call) || call.RType != nil || len(call.Args) != 1 || len(call.Args[0].Init()) != 0 {
			return nil
		}
		plan, ok := methods[errorTarget(call)]
		if !ok || !types.IdenticalStrict(plan.target.Type().RecvParams()[0].Type, call.Args[0].Type()) {
			return nil
		}
		return recordQuery(plan.target)
	}
	project := func(list ir.Nodes) {
		found := false
		for _, expr := range list {
			if expr == nil || ir.Any(expr, func(n ir.Node) bool {
				if len(n.Init()) != 0 || n.Op() == ir.ORECV {
					return true
				}
				if call, ok := n.(*ir.CallExpr); ok {
					if query(call) == nil {
						return true
					}
					found = true
				}
				return false
			}) {
				return
			}
		}
		if !found {
			return
		}
		var edit func(ir.Node) ir.Node
		edit = func(n ir.Node) ir.Node {
			if call, ok := n.(*ir.CallExpr); ok {
				x := resolve(call.Args[0])
				if x == nil {
					return n
				}
				plan := methods[errorTarget(call)]
				if budget != nil {
					if plan.cost > *budget {
						reject(call, "record method graph exceeds the checked expansion budget")
						return n
					}
					*budget -= plan.cost
				}
				f := plan.target
				root := f.Type().RecvParams()[0].Nname.(*ir.Name)
				return recordProjector(call, map[*ir.Name]*ir.Name{root: x})(recordQuery(f))
			}
			ir.EditChildren(n, edit)
			return n
		}
		for i, expr := range list {
			list[i] = edit(expr)
		}
	}
	single := func(slot *ir.Node) { list := ir.Nodes{*slot}; project(list); *slot = list[0] }
	ir.Visit(fn, func(n ir.Node) {
		switch n := n.(type) {
		case *ir.IfStmt:
			single(&n.Cond)
		case *ir.ForStmt:
			single(&n.Cond)
		case *ir.ReturnStmt:
			project(n.Results)
		case *ir.AssignStmt:
			if n.X.Op() == ir.ONAME {
				single(&n.Y)
			}
		case *ir.CallExpr:
			if n.Op() == ir.OPRINT || n.Op() == ir.OPRINTLN {
				project(n.Args)
			}
		}
	})
}
