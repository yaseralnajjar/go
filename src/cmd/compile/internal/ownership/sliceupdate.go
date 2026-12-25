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

// expandSliceUpdates keeps a sequence of growing writes in the lifetime
// graph of the local owner. A helper's first argument is its result on
// every exit. Only a private header can stand in for that argument.
// The ordinary checker still has to prove every growth, move and drop.
func expandSliceUpdates(pkg *ir.Package, read func(*ir.Package, *ir.Func) *ir.Func, privateCaps map[*ir.Name]bool) {
	u := sliceUpdates{pkg: pkg, read: read, privateCaps: privateCaps, costs: make(map[*ir.Func]int), used: make(map[*ir.Func]bool)}
	// Bound duplication across diamonds, as for record methods.
	ir.VisitFuncsBottomUp(pkg.Funcs, func(group []*ir.Func, recursive bool) {
		if recursive {
			return
		}
		for _, fn := range group {
			if !concreteBody(fn) || fn.Pragma != 0 || fn.Nname.Addrtaken() || ir.IsIntrinsicSym(fn.Sym()) ||
				pkg.OwnershipTemplates[fn] || pkg.OwnershipMethodOrigins[fn] != nil || !u.frame(fn) {
				continue
			}
			u.costs[fn] = recordCost(fn)
			u.budget += 8 * u.costs[fn]
		}
	})
	if len(u.costs) == 0 && len(pkg.OwnershipTemplates) == 0 {
		return
	}
	// A library retains the typed body, including private dependencies,
	// only when building for a closed import graph. The body has no
	// callable ABI. Every live reference must be expanded and checked.
	if base.Ctxt.Pkgpath != "main" && base.Flag.Cfg.OwnershipRoots != nil {
		for _, fn := range pkg.Funcs {
			if u.costs[fn] != 0 && types.IsExported(fn.Sym().Name) {
				u.export(fn)
			}
		}
	}
	u.expandCalls()
}

// After interface specialization a helper can become an ordinary
// growth frame. Use its checked local body. Reading from the archive
// again would restore the interface parameters and discard type tests.
func expandInterfaceUpdates(pkg *ir.Package, privateCaps map[*ir.Name]bool) {
	if len(pkg.OwnershipInstances) == 0 {
		return
	}
	var candidates []*ir.Func
	for _, fn := range pkg.Funcs {
		if pkg.OwnershipInstances[fn] && sliceUpdateSignature(fn) {
			candidates = append(candidates, fn)
		}
	}
	if len(candidates) == 0 {
		return
	}
	u := sliceUpdates{pkg: pkg, specialized: true, privateCaps: privateCaps, costs: make(map[*ir.Func]int), used: make(map[*ir.Func]bool)}
	ir.VisitFuncsBottomUp(candidates, func(group []*ir.Func, recursive bool) {
		if recursive {
			return
		}
		for _, fn := range group {
			if pkg.OwnershipInstances[fn] && concreteBody(fn) && !fn.Nname.Addrtaken() && u.frame(fn) {
				u.costs[fn] = recordCost(fn)
				u.budget += 8 * u.costs[fn]
			}
		}
	})
	if len(u.costs) != 0 {
		u.expandCalls()
	}
}

func (u *sliceUpdates) expandCalls() {
	pkg := u.pkg
	for _, caller := range pkg.Funcs {
		if u.costs[caller] != 0 || !concreteDeclaration(caller) || !tailFrame(caller) {
			continue
		}
		ir.WithFunc(caller, func() { u.expand(caller, caller) })
	}
	discardUnreferenced(pkg, func(fn *ir.Func) bool {
		return u.used[fn] && !pkg.OwnershipTemplates[fn] && !types.IsExported(fn.Sym().Name)
	})
}

type sliceUpdates struct {
	specialized bool // consume resolved bodies directly
	pkg         *ir.Package
	read        func(*ir.Package, *ir.Func) *ir.Func
	privateCaps map[*ir.Name]bool
	costs       map[*ir.Func]int
	used        map[*ir.Func]bool
	budget      int
}

// SliceUpdateTemplate distinguishes a growth template from the
// checked, bounded writer ABI. Only a direct call can consume it.
func SliceUpdateTemplate(pkg *ir.Package, fn *ir.Func) bool {
	return pkg.OwnershipTemplates[fn] && sliceUpdateSignature(fn)
}

func (u *sliceUpdates) export(fn *ir.Func) {
	if u.costs[fn] == 0 || u.pkg.OwnershipTemplates[fn] {
		return
	}
	markTemplate(u.pkg, fn)
	ir.Visit(fn, func(n ir.Node) {
		if target := directTarget(n); target != nil {
			u.export(target)
		}
	})
}

func (u *sliceUpdates) candidate(fn *ir.Func) bool {
	return u.costs[fn] != 0 || !u.specialized && SliceUpdateTemplate(u.pkg, fn)
}

// Bind each invocation to fresh locals. Re-read nested callees from
// their original body so two callers never share mutable IR.
func (u *sliceUpdates) expand(caller, body *ir.Func) {
	rewriteStatements(body, func(n ir.Node) ir.Nodes {
		slot := sliceUpdateResult(n)
		if slot == nil {
			return nil
		}
		target := directTarget(*slot)
		if !u.candidate(target) || u.costs[target] > u.budget {
			return nil
		}
		call := (*slot).(*ir.CallExpr)
		if !directErrorCall(call) || call.RType != nil || len(call.Fun.Init()) != 0 || len(call.Args) != target.Type().NumParams() {
			return nil
		}
		for i, arg := range call.Args {
			if !types.IdenticalStrict(arg.Type(), target.Type().Param(i).Type) {
				return nil
			}
		}
		arg := call.Args[0]
		dst, _ := arg.(*ir.Name)
		if dst != nil {
			as, ok := n.(*ir.AssignStmt)
			if !ok || as.Def || as.X != dst || slot != &as.Y || dst.Class != ir.PAUTO || !assignmentName(caller, dst) || dst.Addrtaken() {
				return nil
			}
		} else if !plainNil(arg) && arg.Op() != ir.OMAKESLICE {
			return nil
		}
		var frame *ir.Func
		if u.specialized {
			// Only locals need fresh identities here. bindFrame replaces
			// all formal parameters before the body enters its caller.
			frame = ir.NewFunc(target.Pos(), target.Nname.Pos(), target.Sym(), target.Type())
			frame.DeclareParams(false)
			frame.Body = copyFrameBody(frame, target, make(map[ir.Node]ir.Node))
		} else {
			frame = readFrame(u.pkg, target, u.read)
			if frame == nil || !u.frame(frame) {
				return nil
			}
		}
		if target.Sym().Pkg != types.LocalPkg {
			// Private callees can first become visible while reading a body.
			// Charge the same duplication budget as for local declarations.
			if u.costs[target] == 0 {
				u.costs[target] = recordCost(frame)
				u.budget += 8 * u.costs[target]
			}
			RecordTemplateCalls(u.pkg, frame)
		}
		u.budget -= u.costs[target]
		u.used[target] = true
		var prefix, suffix ir.Nodes
		if dst == nil {
			init := ir.NewAssignStmt(arg.Pos(), nil, nil)
			if plainNil(arg) {
				dst = emptySliceSlot(caller, init, arg.Type())
			} else {
				init.Y = arg
				dst = bindOwnerSlot(caller, init, arg.Type())
			}
			prefix.Append(typecheck.Stmt(init))
			*slot = dst
			suffix.Append(n)
		}
		// Growth may no longer use the stack buffer selected for
		// the source call. Preserve the capacity and alias checks
		// used for bounded writers.
		u.privateCaps[dst] = true
		placeSliceUpdate(caller, frame, call, dst)
		u.expand(caller, frame)
		prefix.Append(frame.Body...)
		prefix.Append(suffix...)
		return prefix
	})
}

func sliceUpdateResult(n ir.Node) *ir.Node {
	var slot *ir.Node
	switch n := n.(type) {
	case *ir.AssignStmt:
		if _, ok := n.X.(*ir.Name); !ok || n.Y == nil || !declarationsOnly(n.Init()) {
			return nil
		}
		slot = &n.Y
	case *ir.ReturnStmt:
		if singleReturn(n) == nil {
			return nil
		}
		slot = &n.Results[0]
	default:
		return nil
	}
	if conv, ok := (*slot).(*ir.ConvExpr); ok && conv.Op() == ir.OBYTES2STR && len(conv.Init()) == 0 {
		slot = &conv.X
	}
	return slot
}

func sliceUpdateSignature(fn *ir.Func) bool {
	sig := fn.Type()
	if fn.Sym().Linkname != "" || sig.Recv() != nil || sig.HasShape() || sig.IsVariadic() || sig.NumParams() == 0 || sig.NumResults() != 1 || sig.Result(0).Sym != nil ||
		!fixedSlice(sig.Param(0).Type) || !types.IdenticalStrict(sig.Param(0).Type, sig.Result(0).Type) {
		return false
	}
	for _, f := range sig.Params()[1:] {
		if !scalar(f.Type) && !f.Type.IsString() {
			return false
		}
	}
	return true
}

func (u *sliceUpdates) frame(fn *ir.Func) bool {
	if !sliceUpdateSignature(fn) || !frameParameters(fn) || !tailFrame(fn) || !recordReturns(fn.Body) {
		return false
	}
	p := fn.Type().Param(0).Nname.(*ir.Name)
	forwards := func(v ir.Node) bool {
		call, ok := v.(*ir.CallExpr)
		return ok && len(call.Args) > 0 && call.Args[0] == p && u.candidate(directTarget(call))
	}
	updates := false
	invalid := ir.Any(fn, func(n ir.Node) bool {
		switch n := n.(type) {
		case *ir.AssignStmt:
			updates = updates || selfAppend(n, p) || n.X == p && forwards(n.Y)
		case *ir.ReturnStmt:
			result := singleReturn(n)
			if result == p {
				return false
			}
			updates = updates || forwards(result)
			call, ok := result.(*ir.CallExpr)
			return !ok || len(call.Args) == 0 || call.Args[0] != p || call.Op() != ir.OAPPEND && directTarget(call) == nil
		case *ir.SwitchStmt, *ir.RangeStmt, *ir.SelectStmt:
			return ir.Any(n, func(x ir.Node) bool { return x.Op() == ir.ORETURN })
		}
		return false
	})
	// Leave single append expressions to the bounded writer ABI.
	return updates && !invalid
}

func placeSliceUpdate(caller, frame *ir.Func, call *ir.CallExpr, dst *ir.Name) {
	p := frame.Type().Param(0).Nname.(*ir.Name)
	adoptFrameLocals(caller, frame)
	frame.Body = bindFrame(caller, frame, call, frame.Body, map[*ir.Name]*ir.Name{p: dst})
	lowerSliceExits(caller, frame, dst)
}

func lowerSliceExits(caller, frame *ir.Func, dst *ir.Name) {
	save := func(ret *ir.ReturnStmt, out ir.Nodes) ir.Nodes {
		if v := ret.Results[0]; v != dst {
			out.Append(typecheck.Stmt(ir.NewAssignStmt(ret.Pos(), dst, v)))
		}
		return out
	}
	early := ir.Any(frame, func(n ir.Node) bool { return n.Op() == ir.ORETURN && n != frame.Body[len(frame.Body)-1] })
	lowerFrameExits(caller, frame, early, save)
}

// A single final return needs no done flag. Otherwise join only the
// exits in the structured control flow verified by the caller.
func lowerFrameExits(caller, frame *ir.Func, early bool, save func(*ir.ReturnStmt, ir.Nodes) ir.Nodes) {
	last := len(frame.Body) - 1
	if !early {
		frame.Body = save(frame.Body[last].(*ir.ReturnStmt), frame.Body[:last])
		return
	}
	init := ir.NewAssignStmt(frame.Pos(), nil, ir.NewBool(frame.Pos(), false))
	done := bindOwnerSlot(caller, init, types.Types[types.TBOOL])
	frame.Body = append(ir.Nodes{typecheck.Stmt(init)}, joinFrameExits(frame.Body, done, save)...)
}
