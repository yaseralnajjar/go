// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// A bounded slice can still reach spare capacity. Keep the stronger
// fact only for windows proved against the length of this exact header.
type lengthWindows map[*ir.SliceExpr]*ir.Name

// The returned headers may carry spare capacity back to the caller.
// Prove that nothing else in the body can distinguish it. No recursive
// group can supply its own evidence.
func (windows lengthWindows) recordViews(pkg *ir.Package, funcs []*ir.Func) {
	checked := windows.capacityProofs()
	ir.VisitFuncsBottomUp(funcs, func(group []*ir.Func, recursive bool) {
		if recursive {
			return
		}
		for _, fn := range group {
			fact := pkg.OwnershipSummaries[fn]
			if fact.View.Dynamic && windows.visibleOnly(fn, checked, pkg) {
				fact.ViewWithinLen = true
				saveSummary(pkg, fn, fact)
			}
		}
	})
}

func (windows lengthWindows) visibleOnly(fn *ir.Func, checked capacityProofs, pkg *ir.Package) bool {
	if len(fn.Body) == 0 {
		return false
	}
	var observes func(ir.Node) bool
	observes = func(n ir.Node) bool {
		switch n.Op() {
		case ir.OCLOSURE, ir.OGO, ir.ODEFER:
			return true
		}
		return ir.DoChildrenWithHidden(n, func(v ir.Node) bool {
			if v.Type() != nil && v.Type().IsSlice() && !windows.permits(pkg, fn, checked, n, v) {
				return true
			}
			return observes(v)
		})
	}
	for _, stmt := range fn.Body {
		if observes(stmt) {
			return false
		}
	}
	return true
}

func (windows lengthWindows) withinLengthUpdate(as *ir.AssignStmt, x *ir.Name) bool {
	s, ok := as.Y.(*ir.SliceExpr)
	return ok && s.X == x && windows[s] == x && s.Bounded()
}

// Account for every use of a slice, including intermediate aliases.
// A bound justified only by capacity cannot authorize a projection.
func (windows lengthWindows) permits(pkg *ir.Package, fn *ir.Func, checked capacityProofs, parent, v ir.Node) bool {
	switch n := parent.(type) {
	case *ir.Decl, *ir.ReturnStmt:
		return true
	case *ir.AssignStmt:
		x, ok := n.X.(*ir.Name)
		return ok && (ir.IsBlank(x) || x.Curfn == fn && (x.Class == ir.PAUTO || x.Class == ir.PPARAM && windows.withinLengthUpdate(n, x)))
	case *ir.AssignListStmt:
		return n.Op() == ir.OAS2FUNC || viewTuple(n) != nil
	case *ir.UnaryExpr:
		return n.Op() == ir.OLEN || n.Op() == ir.OCLEAR
	case *ir.SliceExpr:
		// A replayed interval can also cover a saved tail. It can
		// exceed the current length but never the input length.
		return n.X == v && (windows.withinLength(n) || cappedAtLength(n) || pkg.OwnershipIntervals[fn][n].Source == v)
	case *ir.IndexExpr:
		return n.X == v && n.Op() == ir.OINDEX
	case *ir.RangeStmt:
		return n.X == v
	case *ir.BinaryExpr:
		return n.Op() == ir.OCOPY || (n.Op() == ir.OEQ || n.Op() == ir.ONE) && (ir.IsNil(n.X) || ir.IsNil(n.Y))
	case *ir.ConvExpr:
		return readsBytes(n, v) || n.Op() == ir.OCONVNOP && n.Type().IsSlice()
	case *ir.CallExpr:
		return pkg.OwnershipSummaries[directTarget(n)].ViewWithinLen || checked.forwards(n, v)
	}
	return false
}
