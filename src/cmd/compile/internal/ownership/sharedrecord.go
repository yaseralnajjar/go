// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Workers may capture several paths to the same object. Resolve the
// immutable links before collecting writes so every path reaches the
// same guard and join analysis. The links themselves never cross a stack
// boundary. The ordinary owner checks decide which leaves can be shared.
func splitSharedRecords(pkg *ir.Package, main *ir.Func, workers workerRoots) bool {
	var needed ir.NameSet
	for fn := range workers {
		for _, v := range fn.ClosureVars {
			if x := v.Canonical(); x.Curfn == main && recordOperand(x.Type()) {
				needed.Add(x)
			}
		}
	}
	if len(needed) == 0 {
		return true
	}

	// A declaration can only refer to earlier declarations. Follow those
	// edges backwards, then evaluate each initializer once in source order.
	defs := make(map[*ir.AssignStmt]*ir.Name)
	for _, stmt := range slices.Backward(main.Body) {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || !as.Def || as.Y == nil {
			continue
		}
		x := recordLocal(main, as)
		if x == nil || !needed.Has(x) || x.Defn != as || !recordDecl(as, x) || !types.IdenticalStrict(x.Type(), as.Y.Type()) {
			continue
		}
		defs[as] = x
		ir.Visit(as.Y, func(n ir.Node) {
			if y, ok := n.(*ir.Name); ok && y.Curfn == main && recordOperand(y.Type()) {
				needed.Add(y)
			}
		})
	}
	if len(defs) == 0 {
		return true
	}

	roots := make(localRecords)
	var body ir.Nodes
	for _, stmt := range main.Body {
		as, _ := stmt.(*ir.AssignStmt)
		if x := defs[as]; x != nil {
			roots[x] = roots.sharedRecord(main, as.Y, &body)
			if base.Errors() != 0 {
				return false
			}
		} else {
			body.Append(stmt)
		}
	}
	main.Body = body

	// Keep closure names distinct until every edge to main has been
	// checked. A canonical name alone cannot prove a worker's lifetime.
	for _, fn := range pkg.Funcs {
		for _, v := range fn.ClosureVars {
			if r := roots[v.Canonical()]; r != nil {
				if !workers.captures(fn, v) || v.Addrtaken() {
					reject(v, "shared record requires a joined worker capture")
					return false
				}
				roots[v] = r
			}
		}
	}
	for _, fn := range pkg.Funcs {
		if fn == main || workers[fn].root != nil {
			roots.projectShared(fn)
			if base.Errors() != 0 {
				return false
			}
		}
	}
	return true
}

// Reusing a record here shares its field table. No operation may
// replace a field or observe its address. Mutating the object behind
// a pointer is a separate access and must still be synchronized.
func (roots localRecords) sharedRecord(fn *ir.Func, v ir.Node, body *ir.Nodes) *localRecord {
	if r := roots.receiver(v); r != nil {
		return r
	}
	if !recordLiteralValue(v) && !recordAllocation(fn, v) {
		reject(v, "shared record requires a literal or an earlier immutable record")
		return nil
	}
	r := newRecord(nil, nil)
	for key, elt := range recordElements(fn, v) {
		t := elt.Type()
		switch {
		case recordOperand(t):
			r.children[key] = roots.sharedRecord(fn, elt, body)
		case scalar(t), pointer(t) && sharedField(t.Elem()):
			as := ir.NewAssignStmt(elt.Pos(), nil, elt)
			r.fields[key] = bindOwnerSlot(fn, as, t)
			body.Append(typecheck.Stmt(as))
		default:
			reject(elt, "unsupported shared record field")
			return nil
		}
	}
	return r
}

func (roots localRecords) projectShared(fn *ir.Func) {
	replaced := func(x *ir.Name) bool { return roots[x] != nil }
	fn.Dcl = slices.DeleteFunc(fn.Dcl, replaced)
	fn.ClosureVars = slices.DeleteFunc(fn.ClosureVars, replaced)
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		storageTargets(n, func(dst ir.Node) {
			if p, _ := roots.parent(dst); p != nil {
				reject(dst, "cannot replace a shared record field or take its address")
			}
		})
		if p, key := roots.parent(n); p != nil {
			slot := p.fields[key]
			if slot == nil || !types.IdenticalStrict(slot.Type(), n.Type()) {
				reject(n, "shared record requires an initialized field path")
				return n
			}
			return captureLocal(fn, slot)
		}
		if x, ok := n.(*ir.Name); ok && replaced(x) {
			reject(n, "shared record requires a direct field path")
			return n
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	ir.EditChildrenWithHidden(fn, edit)
}
