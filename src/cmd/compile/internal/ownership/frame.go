// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// frameBindings finds straight-line acquisitions in a function containing a
// fixed slice result. Pointer-only functions retain their usual move rules.
// A pointer from new on the stack, a lexical borrow and a returned formal
// have no independently owned allocation to add to this frame.
func frameBindings(fn *ir.Func) map[*ir.Name]*ir.AssignStmt {
	var defs map[*ir.Name]*ir.AssignStmt
	for _, n := range fn.Body {
		as, ok := n.(*ir.AssignStmt)
		if !ok {
			continue
		}
		call, ok := as.Y.(*ir.CallExpr)
		p, local := as.X.(*ir.Name)
		if !ok || !local || p.Defn != as || call.Type() == nil || !call.Type().IsSlice() {
			continue
		}
		if _, ok := fixedCallee(call); !ok {
			continue
		}
		if defs == nil {
			if !fixedHost(fn) {
				return nil
			}
			defs = make(map[*ir.Name]*ir.AssignStmt)
		}
		defs[p] = as
	}
	if defs == nil {
		return nil
	}
	for _, n := range fn.Body {
		as, ok := n.(*ir.AssignStmt)
		if !ok {
			continue
		}
		call, ok := as.Y.(*ir.CallExpr)
		p, local := as.X.(*ir.Name)
		if ok && local && p.Defn == as && p.Type().IsPtr() && call.Op() == ir.OCALLFUNC && relaySource(call) == nil {
			defs[p] = as
		}
	}
	return defs
}

// Local fresh pointer summaries are published after all source bodies have
// been checked. The final audit requires the published fact for both local
// and imported calls.
func pointerFactory(call *ir.CallExpr, checkingSource bool) bool {
	f, ok := call.Fun.(*ir.Name)
	if call.Op() != ir.OCALLFUNC || !ok || f.Class != ir.PFUNC || f.Func == nil || len(call.Init()) != 0 {
		return false
	}
	fn, sig := f.Func, f.Type()
	if fn.Inl != nil || fn.Wrapper() || fn.Dupok() || fn.OClosure != nil || sig.HasShape() || sig.Recv() != nil ||
		!freshPointerType(sig) || !types.Identical(call.Type(), sig.Result(0).Type) || len(call.Args) != sig.NumParams() {
		return false
	}
	for i, f := range sig.Params() {
		if !scalar(f.Type) || !types.Identical(f.Type, call.Args[i].Type()) {
			return false
		}
	}
	fact := typecheck.Target.OwnershipSummaries[fn]
	if checkingSource && concreteBody(fn) {
		return fact.Result == 0 || fact.Result == freshResult
	}
	return fact.Result == freshResult
}

func recordFrameCall(fn *ir.Func, p *ir.Name, call *ir.CallExpr) {
	pkg := typecheck.Target
	if pkg.OwnershipFrameCalls == nil {
		pkg.OwnershipFrameCalls = make(map[*ir.Func]map[*ir.CallExpr]*ir.Name)
	}
	calls := pkg.OwnershipFrameCalls[fn]
	if calls == nil {
		calls = make(map[*ir.CallExpr]*ir.Name)
		pkg.OwnershipFrameCalls[fn] = calls
	}
	calls[call] = p
	call.NoInline = true
}

// allowedFrameUse checks a use of the binding itself. The usual borrow
// checker separately validates the projections and the callee's effects.
func allowedFrameUse(p *ir.Name, parent ir.Node, def *ir.AssignStmt) bool {
	switch x := parent.(type) {
	case *ir.AssignStmt:
		return x == def && x.X == p
	case *ir.Decl:
		return x.X == p
	case *ir.CallExpr:
		if borrowRuntimeCall(x) == "ownershipFree" {
			return p.Type().IsPtr() && len(x.Args) == 2 && x.Args[0] == p
		}
		return frameBorrowArg(x, p)
	case *ir.IndexExpr:
		return x.Op() == ir.OINDEX && x.X == p && (p.Type().IsSlice() || p.Type().Elem().IsArray())
	case *ir.StarExpr:
		return p.Type().IsPtr() && x.Op() == ir.ODEREF && x.X == p
	case *ir.SelectorExpr:
		return p.Type().IsPtr() && x.Op() == ir.ODOTPTR && x.X == p
	case *ir.RangeStmt:
		return p.Type().IsSlice() && x.X == p
	case *ir.UnaryExpr:
		return p.Type().IsSlice() && (x.Op() == ir.OLEN || x.Op() == ir.OCAP || x.Op() == ir.OSPTR)
	case *ir.BinaryExpr:
		return p.Type().IsSlice() && (x.Op() == ir.OEQ || x.Op() == ir.ONE) && (ir.IsNil(x.X) || ir.IsNil(x.Y))
	}
	return false
}

// A relay chain keeps borrowing the original pointer as long as the
// result is immediately read or passed to another synchronous borrower.
func relayRoot(call *ir.CallExpr) *ir.Name {
	for {
		switch arg := relaySource(call).(type) {
		case *ir.Name:
			return arg
		case *ir.CallExpr:
			call = arg
		default:
			return nil
		}
	}
}

func borrowedRelayUse(n, parent ir.Node) bool {
	switch p := parent.(type) {
	case *ir.StarExpr:
		return p.Op() == ir.ODEREF && p.X == n
	case *ir.SelectorExpr:
		return p.Op() == ir.ODOTPTR && p.X == n
	case *ir.IndexExpr:
		return p.Op() == ir.OINDEX && p.X == n && n.Type().Elem().IsArray()
	case *ir.CallExpr:
		return frameBorrowArg(p, n)
	}
	return false
}

func frameBorrowArg(call *ir.CallExpr, arg ir.Node) bool {
	f, ok := call.Fun.(*ir.Name)
	if call.Op() != ir.OCALLFUNC || !ok || f.Class != ir.PFUNC || f.Sym().Pkg == ir.Pkgs.Runtime {
		return false
	}
	for i, a := range call.Args {
		if a == arg && i < f.Type().NumParams() && types.Identical(arg.Type(), f.Type().Param(i).Type) {
			return true
		}
	}
	return false
}

func checkFrameUses(fn *ir.Func, defs map[*ir.Name]*ir.AssignStmt) {
	var visit func(ir.Node, ir.Node)
	visit = func(n, parent ir.Node) {
		if call, ok := n.(*ir.CallExpr); ok && call.Type() != nil && call.Type().IsPtr() && defs[relayRoot(call)] != nil && !borrowedRelayUse(call, parent) {
			reject(call, "cannot transfer or reassign an owner in a fixed allocation frame")
		}
		if p, ok := n.(*ir.Name); ok && defs[p] != nil && !allowedFrameUse(p, parent, defs[p]) {
			// bind diagnoses moves and reassignments at their source.
			if _, assignment := parent.(*ir.AssignStmt); !assignment {
				reject(parent, "unsupported use of a fixed allocation owner")
			}
		}
		ir.DoChildrenWithHidden(n, func(child ir.Node) bool { visit(child, n); return false })
	}
	visit(fn, nil)
}
