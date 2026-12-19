// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// An immediate Wait leaves no parent code between launch and completion.
// With no explicit arguments, even a repeated launch cannot write via an
// argument expression. The worker ABI excludes pointer inputs, and the
// ordinary borrow check must still authorize the load at each launch.
func taskOwner(task *ir.Func, x *ir.Name) bool {
	if task.Type().NumParams() != 0 || !pointer(x.Type()) {
		return false
	}
	as, ok := x.Defn.(*ir.AssignStmt)
	if !ok || as.X != x || as.Y == nil {
		return false
	}
	// A fixed stack borrow can supply the same scalar snapshot. The
	// ordinary checker still verifies the address, all uses of the
	// pointer and the location after escape analysis.
	if b, ok := localPointerSource(x.Curfn, as); ok {
		return packageField(b.Root.Type())
	}
	return freshLoanRoot(as.Y) || newInitializer(x.Curfn, as.Y) != nil || literalInitializer(as.Y) != nil
}

// Give each distinct scalar load its own value parameter. For p.X+p.X
// the adapter loads X just once. Unused fields, even large arrays, stay
// in the launching frame. Do not let an address, store, pointer argument
// or use with an initializer disappear during this rewrite.
func (c *taskChecks) captureReads(task *ir.Func, v *ir.Name, index int, values *workerParams, params map[ir.Node]*ir.Name) bool {
	borrowed := map[*ir.Name]bool{v: true}
	loads := make(map[loan]*ir.Name)
	var invalid func(ir.Node, ir.Node) bool
	invalid = func(n, parent ir.Node) bool {
		if n == v {
			return true // the pointer itself reached an unsupported use
		}
		if !borrowProjection(n, borrowed) {
			return ir.DoChildrenWithHidden(n, func(x ir.Node) bool { return invalid(x, n) })
		}
		if !scalarRead(n, parent) {
			return true
		}
		// The same field declaration can occur at several offsets in
		// arrays or repeated nested structs. Deduplicate by location.
		l := projectionRange(n, v)
		if l.root != v.Outer || l.lo < 0 || l.hi-l.lo != n.Type().Size() {
			return true
		}
		if loads[l] == nil {
			arg := taskLoad(n, v)
			loads[l] = values.add(task, index+len(loads), arg)
			if c.loads == nil {
				c.loads = make(map[ir.Node]*ir.Func)
			}
			c.loads[arg] = task
		}
		params[n] = loads[l]
		return false
	}
	for _, stmt := range task.Body {
		if invalid(stmt, nil) {
			return false
		}
	}
	return len(loads) != 0
}

// Copy only a verified projection. Until every capture succeeds the
// worker body must still refer to its own closure variables.
func taskLoad(n ir.Node, v *ir.Name) ir.Node {
	if n == v {
		return v.Outer
	}
	if n.Op() == ir.OLITERAL {
		return n
	}
	arg := ir.Copy(n)
	ir.EditChildrenWithHidden(arg, func(x ir.Node) ir.Node { return taskLoad(x, v) })
	return arg
}
