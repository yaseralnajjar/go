// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A lookup lends a pointer into immutable storage or returns nil. It
// neither allocates a row nor extends the lifetime of a search key.
func rowLookupSignature(fn *ir.Func) bool {
	sig := fn.Type()
	if sig.Recv() != nil || sig.IsVariadic() || sig.HasShape() || fn.Wrapper() || fn.Sym().Linkname != "" ||
		sig.NumResults() != 1 || sig.Result(0).Sym != nil || borrowedHeaders(sig.Result(0).Type) != textHeader {
		return false
	}
	for _, f := range sig.Params() {
		if !copyValue(f.Type) {
			return false
		}
	}
	return true
}

func rowLookup(fn *ir.Func) bool {
	return fn != nil && typecheck.Target.OwnershipSummaries[fn].Result == rowResult
}

// Accept only a direct element address. The defining package and
// every importer check the table independently. In particular a local
// slice of the same type cannot stand in for the package variable.
func returnedRow(fn *ir.Func, v ir.Node) *ir.IndexExpr {
	a, ok := v.(*ir.AddrExpr)
	if !ok || a.Op() != ir.OADDR || len(a.Init()) != 0 || !types.Identical(a.Type(), fn.Type().Result(0).Type) {
		return nil
	}
	i, ok := a.X.(*ir.IndexExpr)
	if !ok || i.Op() != ir.OINDEX || len(i.Init()) != 0 || !rowTable(i.X) ||
		!types.Identical(i.Type(), i.X.Type().Elem()) || !types.Identical(i.Type(), a.Type().Elem()) {
		return nil
	}
	return i
}

func (c *checker) returnRow(v ir.Node) {
	if ir.IsNil(v) && len(v.Init()) == 0 {
		return
	}
	i := returnedRow(c.fn, v)
	if i == nil {
		reject(v, "expected a direct address in a read-only record table")
		return
	}
	c.checkRowIndex(i)
}

// Identifying the binding by its defining call also protects uses
// outside ordinary expression checking, such as assignment targets.
func rowBinding(x *ir.Name) *ir.AssignStmt {
	if x.Class != ir.PAUTO || !x.Type().IsPtr() {
		return nil
	}
	as, ok := x.Defn.(*ir.AssignStmt)
	if !ok || as.X != x || !as.Def {
		return nil
	}
	target := directTarget(as.Y)
	if !rowLookup(target) && !elementLookup(target) {
		return nil
	}
	return as
}

func rowBorrowUse(fn *ir.Func, x *ir.Name, as *ir.AssignStmt, parent, grand ir.Node) bool {
	if x.Curfn != fn || x.IsClosureVar() || x.Addrtaken() {
		return false
	}
	switch n := parent.(type) {
	case *ir.Decl:
		return n.X == x
	case *ir.AssignStmt:
		return n == as
	case *ir.BinaryExpr:
		return nilOperand(n) == x
	}
	return rowField(parent, x) && tableValueRead(parent, grand)
}

func (c *checker) checkLookup(call *ir.CallExpr, use ir.Node, row *ir.Name) {
	if c.effects.lookups == nil {
		c.effects.lookups = make(map[*ir.CallExpr]lookupGuard)
	}
	target := directTarget(call)
	c.effects.lookups[call] = lookupGuard{stmt: use, row: row, target: target, input: lookupInput(call)}
	c.call(call, false)
	if rowLookup(target) || elementLookup(target) {
		// Preserve the origin of the borrow for the pre-walk audit.
		call.NoInline = true
	}
}

func (c *checker) bindLookup(x *ir.Name, as *ir.AssignStmt) {
	call := as.Y.(*ir.CallExpr)
	if x.Curfn != c.fn || x.Addrtaken() || x.IsClosureVar() || ir.Reassigned(x) ||
		len(call.Init()) != 0 || call.GoDefer || call.IsDDD || !types.Identical(x.Type(), call.Type()) {
		reject(as, "lookup requires a single immutable binding")
		return
	}
	if elementLookup(directTarget(call)) {
		root := lookupInput(call)
		if root == nil {
			reject(call, "element lookup requires a stable slice argument")
			return
		}
		if c.tables.global(root) {
			// This particular invocation borrows immutable static data.
			c.tables[x] = frozenSet{}
		} else {
			l, ok := c.reborrows[x]
			if !ok || l != whole(root).unknown() || c.borrow(root).root != root {
				reject(call, "cannot establish the lifetime of the returned element")
				return
			}
			c.borrowRoots[x] = root
		}
	}
	c.checkLookup(call, as, x)
	if c.borrowRoots[x] == nil {
		c.live[x] = -1
	}
	c.bindings = append(c.bindings, x)
}

func (c *checker) testLookup(test *ir.BinaryExpr) bool {
	switch x := nilOperand(test).(type) {
	case *ir.Name:
		return rowBinding(x) != nil && (c.live[x] == -1 || c.borrowRoots[x] != nil)
	case *ir.CallExpr:
		if rowLookup(directTarget(x)) && !x.GoDefer && !x.IsDDD {
			c.checkLookup(x, test, nil)
			return true
		}
	}
	return false
}
