// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A helper can write through an interface after allocating or transforming
// its input. The caller owns the destination slice, so check all the
// writes in that frame together with later views, growth and cleanup.
// Work bottom up so every nested call has already been expanded.
func expandBuilderFrames(pkg *ir.Package, plans map[*ir.Func]builderPlan) {
	if len(plans) == 0 || base.Ctxt.Pkgpath != "main" {
		return
	}
	frames := newReceiverFrames()
	for _, fn := range pkg.Funcs {
		if concreteBody(fn) {
			frames.budget += 8 * recordCost(fn)
		}
	}
	ir.VisitFuncsBottomUp(pkg.Funcs, func(group []*ir.Func, recursive bool) {
		for _, fn := range group {
			if !concreteBody(fn) || plans[fn].op != ir.OXXX {
				continue
			}
			if len(frames.cost) != 0 {
				ir.WithFunc(fn, func() { frames.expand(fn, nil) })
			}
			if !recursive && builderFrame(fn, plans) {
				frames.cost[fn] = recordCost(fn)
			}
		}
	})
	discardUnreferenced(pkg, func(fn *ir.Func) bool { return frames.cost[fn] != 0 })
}

type receiverFrames struct {
	cost   map[*ir.Func]int
	budget int
}

func newReceiverFrames() receiverFrames {
	return receiverFrames{cost: make(map[*ir.Func]int)}
}

// Expand only complete statements. The same budget covers every helper
// copied along a chain, including paths through a forwarding diamond.
func (f *receiverFrames) expand(fn *ir.Func, accepts func(ir.Node) bool) bool {
	changed := false
	rewriteRecordCalls(fn, func(stmt ir.Node) ir.Nodes {
		call := boundFrameCall(fn, stmt, frameResultBindings)
		if call == nil || call.Op() != ir.OCALLFUNC || !frameOperation(call) || call.Reshape {
			return nil
		}
		target := directTarget(call)
		cost := f.cost[target]
		if cost == 0 || len(call.Args) != target.Type().NumParams() || len(call.Fun.Init()) != 0 || accepts != nil && !slices.ContainsFunc(call.Args, accepts) {
			return nil
		}
		if cost > f.budget {
			reject(stmt, "receiver calls exceed the checked expansion budget")
			return nil
		}
		body := placeReceiverFrame(fn, target, call, stmt)
		if len(body) > 0 {
			f.budget -= cost
			changed = true
		}
		return body
	})
	return changed
}

// Interface specialization may have introduced private result slots.
// Require the complete declaration sequence even for those temporaries.
func frameResultBindings(fn *ir.Func, as *ir.AssignListStmt) bool {
	return declaredBindings(fn, as, assignmentName) || recordResultBindings(fn, as)
}

func builderPointer(t *types.Type) bool { return t.IsPtr() && builderType(t.Elem()) }

func builderFrame(fn *ir.Func, plans map[*ir.Func]builderPlan) bool {
	return receiverFrame(fn, builderPointer, func(c *ir.CallExpr) bool { return plans[directTarget(c)].op != ir.OXXX })
}

// receiverFrame checks the control flow and result convention shared by
// helpers that must operate on a caller's private storage.
func receiverFrame(fn *ir.Func, receiver func(*types.Type) bool, uses func(*ir.CallExpr) bool) bool {
	sig := fn.Type()
	if fn.OClosure != nil || sig.Recv() != nil || sig.IsVariadic() || sig.HasShape() || fn.Nname.Addrtaken() || ir.IsIntrinsicSym(fn.Sym()) ||
		fn.Sym().Linkname != "" || types.IsExported(fn.Sym().Name) || fn.Pragma&^ir.Noinline != 0 {
		return false
	}
	found := false
	for _, p := range sig.Params() {
		if receiver(p.Type) {
			found = true
		} else if !copyResult(p.Type) && !view(p.Type) {
			return false
		}
	}
	if !found || !frameParameters(fn) {
		return false
	}
	writes := indexOracle(fn)
	for _, p := range sig.Params() {
		if receiver(p.Type) && writes().Reassigned(p.Nname.(*ir.Name)) {
			return false
		}
	}
	for _, r := range sig.Results() {
		if !scalar(r.Type) && r.Type != types.ErrorType {
			return false
		}
		if r.Sym != nil {
			x, ok := r.Nname.(*ir.Name)
			if !ok || x.Class != ir.PPARAMOUT || x.Curfn != fn || x.Addrtaken() || r.Sym.IsBlank() {
				return false
			}
		}
	}
	if sig.NumResults() != 0 && !recordReturns(fn.Body) {
		return false
	}
	used := false
	invalid := ir.Any(fn, func(n ir.Node) bool {
		switch v := n.(type) {
		case *ir.ReturnStmt:
			values := recordReturnValues(fn, v)
			if len(v.Init()) != 0 || len(values) != sig.NumResults() {
				return true
			}
			if len(values) > 1 && resultCallInit(values[0]) != nil {
				call := resultInvocation(values)
				if call != nil && call.Op() == ir.OCALLINTER && uses(call) && frameOperation(call) {
					used = true
				} else if !directErrorCall(call) {
					return true
				}
				return !verifiedResultTemps(fn, sig, resultCallInit(values[0]), values)
			}
			// Separate stores into private slots must preserve the order
			// of observable reads relative to subsequent calls.
			if len(values) > 1 && !canSnapshotInputs(sig.Results(), values, false) {
				return true
			}
		case *ir.CallExpr:
			if uses(v) {
				used = true
			}
		}
		switch n.Op() {
		case ir.OGO, ir.ODEFER, ir.ORECOVER, ir.OCLOSURE, ir.OGOTO, ir.OLABEL:
			return true
		case ir.ORANGE, ir.OSWITCH, ir.OSELECT:
			return ir.Any(n, func(child ir.Node) bool { return child.Op() == ir.ORETURN })
		}
		return false
	})
	return used && !invalid
}

// A stable receiver means that lifting the call cannot change the
// destination of a write. Evaluate every other argument exactly once.
// The final builder audit must recognize every use of the original slot.
func placeReceiverFrame(caller, target *ir.Func, call *ir.CallExpr, stmt ir.Node) ir.Nodes {
	sig := target.Type()
	if as, ok := stmt.(*ir.AssignListStmt); ok && len(as.Lhs) != sig.NumResults() {
		return nil
	}
	if ret, ok := stmt.(*ir.ReturnStmt); ok && len(ret.Results) != sig.NumResults() {
		return nil
	}
	// An empty interface may still hold a value waiting for the local
	// interface pass. Record the required type at the original read.
	// The later pass removes the assertion only for one proven slot.
	args := slices.Clone(call.Args)
	for i, arg := range args {
		t := sig.Param(i).Type
		if builderPointer(t) && !stableBuilder(caller, arg) {
			return nil
		}
		if types.Identical(t, arg.Type()) {
			continue
		}
		x, ok := arg.(*ir.Name)
		if !ok || !x.Type().IsEmptyInterface() || !packageField(t) || !types.IdenticalStrict(make(receiverOrigins).lookup(x), t) {
			return nil
		}
		extract := ir.NewTypeAssertExpr(x.Pos(), x, t)
		extract.SetTypecheck(1)
		args[i] = extract
	}
	if !canSnapshotInputs(sig.Params(), args, true) {
		return nil
	}

	copies := make(map[ir.Node]ir.Node)
	var pre, body, results ir.Nodes
	for i, arg := range args {
		param := sig.Param(i).Nname.(*ir.Name)
		if builderPointer(param.Type()) || forwardedHeader(caller, arg, param) || forwardedBox(caller, arg, param) {
			copies[param] = arg
			continue
		}
		as := ir.NewAssignStmt(arg.Pos(), nil, arg)
		copies[param] = bindOwnerSlot(caller, as, param.Type())
		body.Append(typecheck.Stmt(as))
	}
	// Named results are ordinary locals during execution. Keep their
	// storage separate from the commit slots so returns such as
	// "return y, x" read both original values, including on loop exits.
	var named ir.Nodes
	for _, r := range sig.Results() {
		if r.Sym != nil {
			x := caller.NewLocal(call.Pos(), r.Sym, r.Type)
			init := ir.NewAssignStmt(call.Pos(), x, ir.NewZero(call.Pos(), r.Type))
			x.Defn, init.Def = init, true
			init.PtrInit().Append(ir.NewDecl(call.Pos(), ir.ODCL, x))
			copies[r.Nname.(*ir.Name)] = x
			named.Append(x)
			body.Append(typecheck.Stmt(init))
		}
		as := ir.NewAssignStmt(call.Pos(), nil, ir.NewZero(call.Pos(), r.Type))
		results.Append(bindOwnerSlot(caller, as, r.Type))
		pre.Append(typecheck.Stmt(as))
	}
	list := copyFrameBody(caller, target, copies)
	if ir.Any(target, func(n ir.Node) bool { return n.Op() == ir.ORETURN }) {
		flag := ir.NewAssignStmt(call.Pos(), nil, ir.NewBool(call.Pos(), false))
		done := bindOwnerSlot(caller, flag, types.Types[types.TBOOL])
		body.Append(typecheck.Stmt(flag))
		list = joinFrameExits(list, done, func(ret *ir.ReturnStmt, out ir.Nodes) ir.Nodes {
			values := ret.Results
			if len(values) == 0 {
				values = named
			}
			if inner := resultInvocation(values); len(values) > 1 && inner != nil {
				values = bindRecordCall(caller, inner, &out)
			}
			for i, v := range values {
				out.Append(typecheck.Stmt(ir.NewAssignStmt(ret.Pos(), results[i], v)))
			}
			return out
		})
	}
	pre.Append(typecheck.Stmt(ir.NewBlockStmt(call.Pos(), append(body, list...))))
	switch x := stmt.(type) {
	case *ir.AssignStmt:
		x.Y = results[0]
	case *ir.AssignListStmt:
		// All destinations are plain locals. The result slots are fresh
		// and hold the entire tuple before the first destination changes.
		for i, dst := range x.Lhs {
			if ir.IsBlank(dst) {
				continue
			}
			name := dst.(*ir.Name)
			as := ir.NewAssignStmt(stmt.Pos(), name, results[i])
			if name.Defn == stmt {
				as.Def = true
				name.Defn = as
				as.PtrInit().Append(ir.NewDecl(stmt.Pos(), ir.ODCL, name))
			}
			pre.Append(typecheck.Stmt(as))
		}
		return pre
	case *ir.ReturnStmt:
		x.Results = results
	case *ir.CallExpr:
		return pre
	}
	return append(pre, stmt)
}

// The only repeated expressions are stable addresses and reads of
// immutable names. The final slot audit also checks all hidden uses.
func stableBuilder(fn *ir.Func, arg ir.Node) bool {
	if len(arg.Init()) != 0 {
		return false
	}
	switch x := arg.(type) {
	case *ir.Name:
		return x.Curfn == fn && !x.Addrtaken() && !x.IsClosureVar() && !ir.Reassigned(x)
	case *ir.AddrExpr:
		v, ok := x.X.(*ir.Name)
		return ok && x.Op() == ir.OADDR && x.Prealloc == nil && v.Curfn == fn && v.Class == ir.PAUTO && !v.IsClosureVar()
	}
	return false
}

// A read-only header passed through another helper still names the
// original slice. Retain that identity for loan analysis. Element writes
// remain visible in the copied body and are checked in the caller.
func forwardedHeader(fn *ir.Func, arg ir.Node, param *ir.Name) bool {
	x, ok := arg.(*ir.Name)
	return ok && view(param.Type()) && x.Curfn == fn && !x.IsClosureVar() && !ir.Reassigned(x) && !ir.Reassigned(param)
}

// A forwarding frame may pass a string or slice through an empty
// interface. Preserve a stable header at each direct call instead
// of storing it in an interface local with an independent lifetime.
// All uses still have to pass concrete argument and loan checking.
func forwardedBox(fn *ir.Func, arg ir.Node, param *ir.Name) bool {
	if !param.Type().IsEmptyInterface() || param.Addrtaken() {
		return false
	}
	v := concreteArgument(arg, param.Type(), true)
	if v == nil || !v.Type().IsString() && !view(v.Type()) {
		return false
	}
	if x, ok := v.(*ir.Name); ok {
		if x.Curfn != fn || ir.Reassigned(x) {
			return false
		}
	} else if v.Op() != ir.OLITERAL {
		return false
	}
	var w nodeWalk
	w.visit = func(n ir.Node) bool {
		if n != param {
			return w.children(n)
		}
		call, ok := w.parent.(*ir.CallExpr)
		return !ok || directTarget(call) == nil || !slices.Contains(call.Args, n) || !frameOperation(call)
	}
	return !w.visit(param.Curfn)
}
