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
		sig.NumResults() != 1 || sig.Result(0).Sym != nil || !textRecord(sig.Result(0).Type) {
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
	if !ok || as.X != x || !as.Def || !rowLookup(directTarget(as.Y)) {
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
		guard, ok := grand.(*ir.IfStmt)
		return ok && guard.Cond == n && len(guard.Init()) == 1 && guard.Init()[0] == as && n.Op() == ir.ONE && n.X == x && ir.IsNil(n.Y)
	}
	return rowField(parent, x) && tableValueRead(parent, grand)
}
