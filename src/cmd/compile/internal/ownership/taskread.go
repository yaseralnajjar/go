// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// An immediate Wait leaves no parent code between launch and completion.
// With no explicit arguments, even a repeated launch cannot write via an
// argument expression. The worker ABI excludes pointer inputs, and the
// ordinary borrow check must still authorize the load at each launch.
func taskOwner(task *ir.Func, x *ir.Name) bool {
	if task.Type().NumParams() != 0 || !pointer(x.Type()) || !scalar(x.Type().Elem()) && !x.Type().Elem().IsStruct() {
		return false
	}
	as, ok := x.Defn.(*ir.AssignStmt)
	return ok && as.X == x && as.Y != nil && (freshLoanRoot(as.Y) || newInitializer(x.Curfn, as.Y) != nil || literalInitializer(as.Y) != nil)
}

// Give each distinct scalar load its own value parameter. For p.X+p.X
// the adapter loads X just once. Unused fields, even large arrays, stay
// in the launching frame. Do not let an address, store, pointer argument
// or use with an initializer disappear during this rewrite.
func (c *taskChecks) captureReads(task *ir.Func, v *ir.Name, index int, values *workerParams, params map[ir.Node]*ir.Name) bool {
	fields := make(map[*types.Field]*ir.Name)
	var invalid func(ir.Node, ir.Node, ir.Node) bool
	invalid = func(n, parent, grand ir.Node) bool {
		if n != v {
			return ir.DoChildrenWithHidden(n, func(x ir.Node) bool { return invalid(x, n, parent) })
		}
		if parent == nil || len(parent.Init()) != 0 || !scalarRead(parent, grand) {
			return true
		}
		var field *types.Field // nil denotes a scalar dereference
		switch place := parent.(type) {
		case *ir.StarExpr:
			if place.Op() != ir.ODEREF || place.X != v {
				return true
			}
		case *ir.SelectorExpr:
			if place.Op() != ir.ODOTPTR || place.X != v || place.Selection == nil {
				return true
			}
			field = place.Selection
		default:
			return true
		}
		if fields[field] == nil {
			arg := ir.Copy(parent)
			if field == nil {
				arg.(*ir.StarExpr).X = v.Outer
			} else {
				arg.(*ir.SelectorExpr).X = v.Outer
			}
			fields[field] = values.add(task, index+len(fields), arg)
			if c.loads == nil {
				c.loads = make(map[ir.Node]*ir.Func)
			}
			c.loads[arg] = task
		}
		params[parent] = fields[field]
		return false
	}
	for _, stmt := range task.Body {
		if invalid(stmt, nil, nil) {
			return false
		}
	}
	return len(fields) != 0
}
