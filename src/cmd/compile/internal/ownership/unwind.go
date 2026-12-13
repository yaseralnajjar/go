// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A resultless private helper can report an escaping panic with one bool.
// No panic value crosses a call: the only supported observation is the
// non-nil test in recoveryHandlers. A normal return reports false.
type unwindPlan map[*ir.Func]ir.Node // first uncovered panic or call

// A checked fresh owner is non-nil. A private helper can therefore
// signal failure with nil without changing the successful call ABI.
func (signals unwindPlan) owner(fn *ir.Func) bool {
	return signals[fn] != nil && freshPointerType(fn.Type())
}

func directTarget(n ir.Node) *ir.Func {
	if call, ok := n.(*ir.CallExpr); ok && call.Op() == ir.OCALLFUNC {
		if name, ok := call.Fun.(*ir.Name); ok && name.Class == ir.PFUNC {
			return name.Func
		}
	}
	return nil
}

// planUnwind visits callees first so that a call reports a panic exactly
// when its callee can let one escape. Only the statements following an
// unconditional handler are protected. Closures have their own handlers.
func planUnwind(pkg *ir.Package, handlers recoverySites, local map[*ir.Func]bool) unwindPlan {
	if len(handlers) == 0 {
		return nil // localPanic will reject any panic
	}
	called := make(map[*ir.Func]bool)
	signals := make(unwindPlan)
	ir.VisitFuncsBottomUp(pkg.Funcs, func(group []*ir.Func, recursive bool) {
		for _, fn := range group {
			if !local[fn] {
				continue
			}
			protected := false
			for _, stmt := range fn.Body {
				if d, ok := stmt.(*ir.GoDeferStmt); ok && handlers[d] {
					protected = true
					continue
				}
				ir.Visit(stmt, func(n ir.Node) {
					callee := directTarget(n)
					if callee != nil {
						called[callee] = true
					}
					if !protected && signals[fn] == nil && (n.Op() == ir.OPANIC || signals[callee] != nil) {
						signals[fn] = n
					}
				})
			}
			// A recursive group has no callee-first ordering or bounded
			// stack proof. Reject the group as soon as any effect enters it.
			if recursive && signals[fn] != nil {
				reject(fn, "panicking helper cannot be recursive")
			}
		}
	})
	if len(signals) == 0 {
		return nil
	}
	for _, fn := range pkg.Funcs {
		if signals[fn] == nil {
			continue
		}
		if !called[fn] || !concreteBody(fn) || fn.Type().NumResults() != 0 && !signals.owner(fn) ||
			fn.Type().IsVariadic() || types.IsExported(fn.Sym().Name) ||
			fn.Sym().Linkname != "" || fn.IsPackageInit() || handoffWorker(fn) ||
			types.LocalPkg.Name == "main" && fn.Sym().Name == "main" {
			at := signals[fn]
			if at.Op() == ir.OPANIC {
				reject(at, "panic requires an earlier unconditional recovery handler here or in a checked caller of a private helper returning no result or a fresh owner")
			} else {
				reject(at, "call to panicking helper requires an earlier unconditional recovery handler here or in a checked caller of a private helper returning no result or a fresh owner")
			}
		}
	}
	return signals
}

func (signals unwindPlan) declare(pkg *ir.Package) {
	if len(signals) == 0 {
		return
	}
	for _, fn := range pkg.Funcs {
		if signals[fn] == nil {
			continue
		}
		if signals.owner(fn) {
			saveSummary(pkg, fn, ir.OwnershipSummary{Unwinds: true})
			continue
		}
		// Follow ir.Func.DeclareParams without rebuilding parameter names
		// already referenced by the typed body.
		pos := fn.Pos()
		out := ir.NewNameAt(pos, fn.Sym().Pkg.LookupNum("~r", 0), types.Types[types.TBOOL])
		out.Class, out.Curfn = ir.PPARAMOUT, fn
		result := types.NewField(pos, nil, out.Type())
		result.Nname = out
		params := fn.Type().Params()
		fn.Dcl = slices.Insert(fn.Dcl, len(params), out)
		fn.Nname.SetType(types.NewSignature(nil, params, []*types.Field{result}))
		saveSummary(pkg, fn, ir.OwnershipSummary{Unwinds: true})
	}
}

// verify checks every reference after lowering, including generated calls
// and hidden operands. A helper must supply either the condition of an
// unwind check or the pointer tested by a guarded acquisition. No go,
// defer or function value can discard the result.
func (signals unwindPlan) verify(funcs []*ir.Func, handlers recoverySites) {
	if len(handlers) == 0 {
		return
	}
	guarded := make(map[*ir.AssignStmt]bool)
	var visit func(n, parent, grandparent ir.Node) bool
	visit = func(n, parent, grandparent ir.Node) bool {
		if block, ok := n.(*ir.BlockStmt); ok && len(block.List) == 2 {
			as, _ := block.List[0].(*ir.AssignStmt)
			if as != nil && signals.owner(directTarget(as.Y)) && checkedAcquisition(block) {
				guarded[as] = true
			}
		}
		// Capturing handlers now have explicit pointer parameters. No
		// reference to their original closure or defer may survive.
		if handlers[n] {
			reject(n, "incomplete recovery handler lowering")
		}
		if name, ok := n.(*ir.Name); ok && name.Class == ir.PFUNC && signals[name.Func] != nil {
			call, _ := parent.(*ir.CallExpr)
			if signals.owner(name.Func) {
				as, _ := grandparent.(*ir.AssignStmt)
				if name != name.Func.Nname || call == nil || call.Fun != name || call.GoDefer || as == nil || as.Y != call || !guarded[as] {
					reject(name, "panicking owner factory requires a checked assignment")
				}
				return false
			}
			guard, _ := grandparent.(*ir.IfStmt)
			if name != name.Func.Nname || call == nil || call.Fun != name || call.GoDefer ||
				call.Op() != ir.OCALLFUNC || call.Type() != types.Types[types.TBOOL] ||
				guard == nil || guard.Cond != call || len(guard.Else) != 0 ||
				len(guard.Body) == 0 || guard.Body[len(guard.Body)-1].Op() != ir.ORETURN {
				reject(parent, "panicking helper requires a direct checked call")
			}
		}
		return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return visit(child, n, parent) })
	}
	for _, fn := range funcs {
		for _, stmt := range fn.Body {
			visit(stmt, fn, nil)
		}
	}
}
