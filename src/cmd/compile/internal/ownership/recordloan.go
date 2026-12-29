// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// RecordDispatchTarget identifies a candidate body for the unified reader.
// An actual call needs both a checked method and a stable local receiver.
func RecordDispatchTarget(call *ir.CallExpr, t *types.Type) *ir.Func {
	if t == nil || !recordReceiver(t) || builderPointer(t) {
		return nil
	}
	sel, ok := call.Fun.(*ir.SelectorExpr)
	if !ok || sel.Op() != ir.ODOTINTER || sel.Selection == nil || !typecheck.Implements(t, sel.X.Type()) {
		return nil
	}
	name := ir.MethodExprName(typecheck.NewMethodExpr(sel.Pos(), t, sel.Selection.Sym))
	if name == nil || name.Func == nil || !recordAccessMethod(name.Func) || !types.IdenticalStrict(name.Func.Type().Recv().Type, t) {
		return nil
	}
	for _, p := range name.Func.Type().Params() {
		if p.Type.IsInterface() {
			return nil
		}
	}
	return name.Func
}

// An interface field can itself borrow a record carrying interface fields.
// Project the outer records first, keeping each borrowed receiver intact
// until all calls on it have been resolved to the original allocation.
func projectRecordLoans(pkg *ir.Package, d *dispatchRecords, methods recordMethods) {
	if base.Ctxt.Pkgpath != "main" || len(methods) == 0 {
		return
	}
	targets := make(map[*ir.Func]*ir.Func)
	typeset := make(map[*types.Type]bool)
	for _, fn := range pkg.Funcs {
		orig := pkg.OwnershipMethodOrigins[fn]
		if orig != nil && methods[fn].target != nil && targets[orig] == nil {
			targets[orig] = fn
			typeset[orig.Type().Recv().Type] = true
		}
	}
	if len(targets) == 0 {
		return
	}
	var frames receiverFrames
	for _, fn := range pkg.Funcs {
		if !concreteCaller(fn) || methods[fn].target != nil {
			continue
		}
		keep := boxedRecords(fn, typeset)
		if len(keep) == 0 {
			continue
		}
		if frames.cost == nil {
			frames = recordLoanFrames(pkg, methods)
		}
		d.splitExcept(fn, interfaceField, keep)
		if base.Errors() != 0 {
			return
		}
		ir.WithFunc(fn, func() {
			for {
				foldStableAliases(fn, interfaceParameterType)
				loans := recordLoanBindings(fn, keep)
				accepts := func(a ir.Node) bool {
					if x, ok := a.(*ir.Name); ok {
						return loans[x] != nil
					}
					return keep.Has(boxedRecord(a))
				}
				if !frames.expand(fn, accepts) {
					resolveRecordLoans(fn, loans, targets)
					break
				}
			}
		})
		d.projectMethods(fn, methods)
	}
	if len(frames.cost) != 0 {
		discardUnreferenced(pkg, func(f *ir.Func) bool { return frames.cost[f] != 0 })
	}
}

func boxedRecord(n ir.Node) *ir.Name {
	box, ok := n.(*ir.ConvExpr)
	if !ok || box.Op() != ir.OCONVIFACE || !interfaceParameterType(box.Type()) {
		return nil
	}
	x, _ := box.X.(*ir.Name)
	return x
}

// Keep only direct, immutable pointers to allocations in this frame.
// The conversion itself is checked at the definition of each loan.
func boxedRecords(fn *ir.Func, typeset map[*types.Type]bool) ir.NameSet {
	var keep ir.NameSet
	ir.VisitList(fn.Body, func(n ir.Node) {
		x := boxedRecord(n)
		if x == nil || !typeset[x.Type()] || keep.Has(x) || x.Addrtaken() {
			return
		}
		if localRecordReceiver(fn, x, nil) != nil {
			keep.Add(x)
		}
	})
	return keep
}

func recordLoanBindings(fn *ir.Func, keep ir.NameSet) map[*ir.Name]*ir.Name {
	loans := make(map[*ir.Name]*ir.Name)
	writes := indexOracle(fn)
	for _, x := range fn.Dcl {
		as, ok := x.Defn.(*ir.AssignStmt)
		if !ok || !as.Def || as.X != x || recordLocal(fn, as) != x || !recordDecl(as, x) {
			continue
		}
		if root := boxedRecord(as.Y); root != nil && keep.Has(root) && recordBox(as.Y.(*ir.ConvExpr), x.Type()) && !writes().Reassigned(x) {
			loans[x] = root
		}
	}
	return loans
}

// Only nonrecursive private helpers can forward the borrow. Analyze
// them before projection so their original signatures remain intact.
func recordLoanFrames(pkg *ir.Package, methods recordMethods) receiverFrames {
	frames := newReceiverFrames()
	uses := func(c *ir.CallExpr) bool { return c.Op() == ir.OCALLINTER || frames.cost[directTarget(c)] != 0 }
	ir.VisitFuncsBottomUp(pkg.Funcs, func(group []*ir.Func, recursive bool) {
		for _, f := range group {
			if !concreteBody(f) || methods[f].target != nil {
				continue
			}
			cost := recordCost(f)
			frames.budget += 8 * cost
			if !recursive && LocalInterfaceTemplate(f) && receiverFrame(f, templateParameter, uses) {
				frames.cost[f] = cost
			}
		}
	})
	return frames
}

// First check every use, including hidden operands, before retiring a
// box. The remaining program must prove every access on the same root.
func resolveRecordLoans(fn *ir.Func, loans map[*ir.Name]*ir.Name, targets map[*ir.Func]*ir.Func) {
	if len(loans) == 0 {
		return
	}
	type dispatch struct {
		box    *ir.Name
		call   *ir.CallExpr
		target *ir.Func
	}
	var calls []dispatch
	var w nodeWalk
	w.visit = func(n ir.Node) bool {
		if as, ok := n.(*ir.AssignStmt); ok {
			if x, ok := as.X.(*ir.Name); ok && loans[x] != nil && x.Defn == as {
				return false
			}
		}
		if lit, ok := n.(*ir.ClosureExpr); ok {
			for _, v := range lit.Func.ClosureVars {
				delete(loans, v.Canonical())
			}
		}
		x, _ := n.(*ir.Name)
		root := loans[x]
		if root == nil {
			return w.children(n)
		}
		c := receiverCall(x, w.parent, w.grand)
		if _, delayed := w.outer.(*ir.GoDeferStmt); c == nil || delayed || !frameOperation(c) {
			delete(loans, x)
			return false
		}
		target := targets[RecordDispatchTarget(c, root.Type())]
		if target == nil || len(c.Args)+1 != target.Type().NumParams() {
			delete(loans, x)
		} else {
			calls = append(calls, dispatch{x, c, target})
		}
		return false
	}
	for _, stmt := range fn.Body {
		w.visit(stmt)
	}
	for _, d := range calls {
		if root := loans[d.box]; root != nil {
			d.call.SetOp(ir.OCALLFUNC)
			d.call.Fun = d.target.Nname
			d.call.Args = append(ir.Nodes{root}, d.call.Args...)
		}
	}
	if len(loans) != 0 {
		substituteAliases(fn, loans)
	}
}
