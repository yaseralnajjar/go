// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// Ordinary append can use its full small buffer once per stack frame.
// Inlining an owner into a loop shares that one use between iterations.
// A checked call keeps its own frame, so its cap can agree on the first
// invocation and differ on the next one. Inlining a borrower can also
// change which growth strategy the ordinary slice optimizer selects.
func checkAppendCapacity(fn *ir.Func) {
	stableFrame := fn.Pragma&ir.Noinline != 0 || entryFrame(fn)
	var candidates []*ir.CallExpr
	prefix := make(map[*ir.SliceExpr]bool)
	shortens := make(map[*ir.Name]bool)
	exposed := make(map[*ir.Name]bool)
	borrower := make(map[*ir.Name]ir.Node)
	expose := func(n ir.Node, call ir.Node) {
		for {
			switch x := n.(type) {
			case *ir.SliceExpr:
				n = x.X
			case *ir.ConvExpr:
				n = x.X
			case *ir.Name:
				exposed[x] = true
				if call != nil {
					borrower[x] = call
				}
				// A view exposes the capacity policy of its source.
				if def, ok := x.Defn.(*ir.AssignStmt); ok && def.Def && def.X == x && def.Y != nil && x.Type().IsSlice() {
					switch rhs := def.Y.(type) {
					case *ir.Name, *ir.SliceExpr:
						n = rhs
						continue
					case *ir.CallExpr:
						if source := viewSource(rhs); source != nil {
							n = source
							continue
						}
					}
				}
				return
			default:
				return
			}
		}
	}
	ir.VisitList(fn.Body, func(n ir.Node) {
		switch x := n.(type) {
		case *ir.AssignStmt:
			// A proved self-truncation observes length alone. It may
			// leave even a previously nonempty slice empty on reentry.
			if p := prefixTarget(x); p != nil && !x.Def {
				if v := x.Y.(*ir.SliceExpr); v.Op() == ir.OSLICE && v.Bounded() {
					prefix[v] = true
					shortens[p] = true
				}
			}
		case *ir.ClosureExpr:
			for _, v := range x.Func.ClosureVars {
				if v.Type().IsSlice() {
					expose(v.Outer, x)
				}
			}
		case *ir.UnaryExpr:
			if x.Op() == ir.OCAP && x.X.Type().IsSlice() {
				expose(x.X, nil)
			}
		case *ir.SliceExpr:
			// The implicit high bound in s[lo:] is len(s). Any later
			// operation that observes the capacity of that view follows
			// the projection back to its owner through expose.
			if !prefix[x] && (x.High != nil || x.Max != nil) {
				expose(x.X, nil)
			}
		case *ir.CallExpr:
			if x.Op() == ir.OCALLFUNC {
				var call ir.Node
				callee := ir.StaticCalleeName(ir.StaticValue(x.Fun))
				if callee == nil || callee.Func == nil || callee.Func.Pragma&ir.Noinline == 0 {
					call = x
				}
				for _, arg := range x.Args {
					if arg.Type().IsSlice() {
						expose(arg, call)
					}
				}
			} else if x.Op() == ir.OAPPEND && !x.IsDDD && typecheck.Target.OwnershipAppends[x] != nil {
				candidates = append(candidates, x)
			}
		}
	})
	for _, a := range candidates {
		p := a.Args[0].(*ir.Name)
		if !exposed[p] || !canUseAppendBuffer(a, shortens[p]) {
			continue
		}
		if call := borrower[p]; call != nil {
			base.ErrorfAt(call.Pos(), 0, "ownership: slice capacity depends on inlining this borrow (use -l or a //go:noinline borrower)")
		} else if !stableFrame {
			base.ErrorfAt(a.Pos(), 0, "ownership: slice capacity may change if %v is inlined into a loop (use -l or //go:noinline)", fn.Sym())
		}
		delete(exposed, p)
	}
}

// The full-buffer path requires an empty slice, an insufficient old cap,
// and a requested length no larger than the full buffer.
func canUseAppendBuffer(a *ir.CallExpr, shortens bool) bool {
	p := a.Args[0].(*ir.Name)
	width := p.Type().Elem().Size()
	count := int64(len(a.Args) - 1)
	if width == 0 || count*width > int64(base.Debug.VariableMakeThreshold) {
		return false
	}
	if as, ok := p.Defn.(*ir.AssignStmt); ok {
		if call, ok := as.Y.(*ir.CallExpr); ok {
			if _, fixed := fixedCallee(call); fixed {
				// A certified owner always starts with non-zero capacity.
				return false
			}
		}
		if m, ok := as.Y.(*ir.MakeExpr); ok && m.Op() == ir.OMAKESLICE {
			if !shortens && ir.Int64Val(m.Len) != 0 || bound(m.Cap, ir.Int64Val(m.Len)) >= count {
				return false
			}
		}
	}
	return true
}

// Go may also inline main into an explicit caller. Only the program entry
// itself is guaranteed a fresh frame without a noinline directive.
func entryFrame(fn *ir.Func) bool {
	if fn.Sym().Name != "main" || fn.Sym().Pkg.Name != "main" {
		return false
	}
	for _, caller := range typecheck.Target.Funcs {
		for _, stmt := range caller.Body {
			if ir.Any(stmt, func(n ir.Node) bool { return n == fn.Nname }) {
				return false
			}
		}
	}
	return true
}
