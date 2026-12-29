// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A constructor helper can also replace an existing record. Project
// the literal only if its operands are inert. A field supplied from
// the same receiver must stay in its original slot. Any other cross-
// field read would need a snapshot before the first store.
func expandRecordStores(fn *ir.Func, initializers map[*ir.Func]*recordInit) bool {
	params := fn.Type().RecvParams()
	if len(params) == 0 || !recordReceiver(params[0].Type) {
		return false
	}
	root, ok := params[0].Nname.(*ir.Name)
	if !ok || root.Addrtaken() || root.IsClosureVar() || ir.Reassigned(root) {
		return false
	}
	changed := false
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		call, ok := stmt.(*ir.CallExpr)
		if !ok || !directErrorCall(call) || len(call.Fun.Init()) != 0 || call.RType != nil || len(call.Args) == 0 || call.Args[0] != root {
			return nil
		}
		init := initializers[errorTarget(call)]
		if init == nil || len(init.slots) != len(call.Args)-1 || init.lit.Type() != root.Type().Elem() {
			return nil
		}
		for i, arg := range call.Args[1:] {
			key := init.lit.List[init.slots[i]].(*ir.StructKeyExpr)
			if len(arg.Init()) != 0 || !types.IdenticalStrict(key.Field.Type, arg.Type()) {
				return nil
			}
			switch a := arg.(type) {
			case *ir.SelectorExpr:
				if a.Op() != ir.ODOTPTR || a.X != root || a.Prealloc != nil || a.Selection != key.Field {
					return nil
				}
			case *ir.Name:
				if a.Class != ir.PPARAM || a.Curfn != fn || a.Addrtaken() || a.IsClosureVar() {
					return nil
				}
			default:
				if a.Op() != ir.OLITERAL {
					return nil
				}
			}
		}
		literal := init.bind(call, call.Args[1:])
		fields := make(map[*types.Field]ir.Node)
		for _, elt := range literal.List {
			f := elt.(*ir.StructKeyExpr)
			fields[f.Field] = f.Value
		}
		var body ir.Nodes
		for i, f := range literal.Type().Fields() {
			rhs := fields[f]
			if _, same := rhs.(*ir.SelectorExpr); same {
				continue
			}
			if rhs == nil {
				if !scalar(f.Type) && f.Type != types.ErrorType && !fixedSlice(f.Type) {
					return nil
				}
				rhs = ir.NewZero(call.Pos(), f.Type)
			}
			dst := typecheck.DotField(call.Pos(), root, i)
			body.Append(typecheck.Stmt(ir.NewAssignStmt(call.Pos(), dst, rhs)))
		}
		if len(body) != 0 {
			changed = true
		}
		return body
	})
	return changed
}

// A comparison with the receiver can avoid forming a self-reference.
// Recognize only a leading equality test with a bare return. At the
// call, either prove the same address or require distinct dynamic types.
func recordIdentityGuard(fn *ir.Func) bool {
	params := fn.Type().RecvParams()
	if len(params) != 2 || !recordReceiver(params[0].Type) || !interfaceParameterType(params[1].Type) ||
		fn.Type().NumResults() != 0 || len(fn.Body) < 2 {
		return false
	}
	stmt, ok := fn.Body[0].(*ir.IfStmt)
	if !ok || len(stmt.Init()) != 0 || len(stmt.Body) != 1 || len(stmt.Else) != 0 {
		return false
	}
	ret, ok := stmt.Body[0].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != 0 {
		return false
	}
	eq, ok := stmt.Cond.(*ir.BinaryExpr)
	if !ok || eq.Op() != ir.OEQ || eq.RType != nil || len(eq.Init()) != 0 {
		return false
	}
	a, b := eq.X, eq.Y
	if a == params[1].Nname {
		a, b = b, a
	}
	box, ok := a.(*ir.ConvExpr)
	return ok && b == params[1].Nname && box.X == params[0].Nname && recordBox(box, params[1].Type)
}

func recordBox(box *ir.ConvExpr, iface *types.Type) bool {
	return box.Op() == ir.OCONVIFACE && len(box.Init()) == 0 && box.ElemRType == nil && box.ElemElemRType == nil &&
		types.IdenticalStrict(box.Type(), iface) && !box.X.Type().HasShape() && !box.X.Type().IsInterface() &&
		checkedInterfaceOperand(box, box.X.Type(), iface) != nil
}

func sameRecord(a, b ir.Node) bool {
	if len(a.Init()) != 0 || len(b.Init()) != 0 || !types.IdenticalStrict(a.Type(), b.Type()) {
		return false
	}
	if x, ok := a.(*ir.AddrExpr); ok && x.Op() == ir.OADDR {
		y, ok := b.(*ir.AddrExpr)
		if !ok || y.Op() != ir.OADDR || x.Prealloc != nil || y.Prealloc != nil {
			return false
		}
		a, b = x.X, y.X
	}
	x, ok := a.(*ir.Name)
	return ok && x == b && !x.IsClosureVar() && len(x.Init()) == 0
}

// An untouched slice field is the language zero value at the birth
// of a record. Expose its first unconditional store to the same
// declaration and allocation checks as a literal initializer.
func (records localRecords) initialStore(branch *ir.IfStmt) *ir.AssignStmt {
	if len(branch.Init()) != 0 || len(branch.Body) != 1 || len(branch.Else) != 0 {
		return nil
	}
	test, ok := branch.Cond.(*ir.BinaryExpr)
	if !ok || test.Op() != ir.OEQ || len(test.Init()) != 0 || test.RType != nil {
		return nil
	}
	x := nilOperand(test)
	if x == nil || x.Type() == nil || !fixedSlice(x.Type()) {
		return nil
	}
	p, key := records.parent(x)
	if p == nil || p.fields[key] != nil {
		return nil
	}
	as, ok := branch.Body[0].(*ir.AssignStmt)
	if !ok || as.Def || len(as.Init()) != 0 || as.Y == nil {
		return nil
	}
	if root, k := records.parent(as.X); root != p || k != key {
		return nil
	}
	return as
}

// A split record starts with exact scalar initializers and non-nil
// headers for successful make operations, even at length zero. Keep
// those facts within one statement list. Any possible write to a slot
// invalidates its initial value, even on only one arm of a branch.
func (promoted promotedSlices) pruneRecordGuards(fn *ir.Func, list *ir.Nodes) {
	initial := make(map[*ir.Name]ir.Node)
	invalidate := func(x *ir.Name) { delete(initial, x) }
	var dead discardedLocals
	*list = slices.DeleteFunc(*list, func(stmt ir.Node) bool {
		if len(initial) > 0 {
			if branch, ok := stmt.(*ir.IfStmt); ok && unreachableRecordArm(branch, initial) {
				ir.VisitList(branch.Body, dead.collect)
				return true
			}
			anyWithHidden(stmt, func(n ir.Node) bool {
				directWrites(n, invalidate)
				return len(initial) == 0
			})
		}
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || !as.Def || as.Y == nil || len(as.Y.Init()) != 0 {
			return false
		}
		x, ok := as.X.(*ir.Name)
		if !ok || x.Defn != as || x.Addrtaken() || x.Class != ir.PAUTO || x.Curfn != fn || x.IsClosureVar() {
			return false
		}
		if as.Y.Op() == ir.OMAKESLICE && promoted[x] == recordFieldSlice ||
			as.Y.Op() == ir.OLITERAL && x.Type().IsInteger() && x.Sym() != nil && ir.IsSynthetic(x) {
			initial[x] = as.Y
		}
		return false
	})
	if len(dead.NameSet) != 0 {
		dead.remove(fn)
	}
}

func unreachableRecordArm(branch *ir.IfStmt, initial map[*ir.Name]ir.Node) bool {
	test, ok := branch.Cond.(*ir.BinaryExpr)
	if !ok || len(branch.Init()) != 0 || len(branch.Else) != 0 || test.RType != nil || len(test.Init()) != 0 ||
		len(test.X.Init()) != 0 || len(test.Y.Init()) != 0 {
		return false
	}
	if test.Op() == ir.OEQ {
		if x, ok := nilOperand(test).(*ir.Name); ok {
			return initial[x] != nil && initial[x].Op() == ir.OMAKESLICE
		}
	}
	x, ok := test.X.(*ir.Name)
	if !ok || initial[x] == nil || !x.Type().IsInteger() {
		return false
	}
	y, ok := test.Y.(*ir.Name)
	if !ok || initial[y] == nil || !y.Type().IsInteger() {
		return false
	}
	value, known := compareConstants(test.Op(), initial[x], initial[y])
	return known && !value
}
