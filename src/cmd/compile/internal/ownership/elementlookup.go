// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A lookup borrows one element of its slice argument, or returns nil.
// Derive the argument ordinal from the signature on both sides of the
// package boundary. No other parameter may supply storage.
func elementParam(fn *ir.Func) int {
	sig := fn.Type()
	if sig.Recv() != nil || sig.HasShape() || sig.IsVariadic() || !freshPointerType(sig) ||
		sig.Result(0).Sym != nil || fn.Sym().Linkname != "" || fn.Wrapper() || fn.OClosure != nil {
		return -1
	}
	source := -1
	for i, f := range sig.Params() {
		if scalar(f.Type) {
			continue
		}
		if source >= 0 || !view(f.Type) || !types.Identical(f.Type.Elem(), sig.Result(0).Type.Elem()) {
			return -1
		}
		source = i
	}
	return source
}

func elementLookup(fn *ir.Func) bool {
	return fn != nil && typecheck.Target != nil && typecheck.Target.OwnershipSummaries[fn].Result == elementResult
}

// An immutable local preserves the selected address even if a loop
// advances the index before returning. The header itself must still
// designate the incoming slice on every path.
func lookupElement(fn *ir.Func, v ir.Node) *ir.Name {
	if p, ok := v.(*ir.Name); ok {
		as, ok := p.Defn.(*ir.AssignStmt)
		if !ok || !as.Def || as.X != p || p.Curfn != fn || p.Class != ir.PAUTO ||
			p.IsClosureVar() || p.Addrtaken() || !pointer(p.Type()) || ir.Reassigned(p) ||
			!types.Identical(p.Type(), as.Y.Type()) {
			return nil
		}
		v = as.Y
	}
	addr, ok := v.(*ir.AddrExpr)
	if !ok || addr.Op() != ir.OADDR || addr.Prealloc != nil || len(addr.Init()) != 0 {
		return nil
	}
	idx, ok := addr.X.(*ir.IndexExpr)
	if !ok || idx.Op() != ir.OINDEX || idx.RType != nil || len(idx.Init()) != 0 || !types.Identical(idx.Type(), addr.Type().Elem()) {
		return nil
	}
	rows, ok := idx.X.(*ir.Name)
	if !ok || rows.Class != ir.PPARAM || rows.Curfn != fn || !view(rows.Type()) {
		return nil
	}
	return rows
}

func returnsElement(fn *ir.Func) bool {
	i := elementParam(fn)
	if i < 0 {
		return false
	}
	p, _ := fn.Type().Param(i).Nname.(*ir.Name)
	return p != nil && !ir.Reassigned(p) && lookupReturns(fn, func(v ir.Node) bool {
		return lookupElement(fn, v) == p
	})
}

// The exact index is private to the callee. Reserve the entire input
// until the last use of the returned pointer, including indirect reads.
func lookupInput(n ir.Node) *ir.Name {
	call, ok := n.(*ir.CallExpr)
	if !ok {
		return nil
	}
	fn := directTarget(call)
	if !elementLookup(fn) || len(call.Args) != fn.Type().NumParams() {
		return nil
	}
	i := elementParam(fn)
	if i < 0 {
		return nil
	}
	x, _ := call.Args[i].(*ir.Name)
	return x
}

// Every dereference and every call borrowing the returned pointer must
// follow a successful nil test for this binding. Check again before walk,
// when expression lowering may have changed a guard or introduced a use.
func (reads *presenceReads) checkElementUse(fn *ir.Func, x *ir.Name, as *ir.AssignStmt, w *nodeWalk) {
	if x.Curfn != fn || x.IsClosureVar() || x.Addrtaken() {
		reject(x, "cannot retain a borrowed element")
		return
	}
	if w.parent == as || w.parent != nil && w.parent.Op() == ir.ODCL || nilOperand(w.parent) == x {
		return
	}
	if !localBorrowUse(x, as, w.parent, w.grand) {
		reject(x, "element lookup requires a guarded borrow")
		return
	}
	*reads = append(*reads, presenceRead{w.parent, x})
}
