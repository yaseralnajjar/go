// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

func freshStringType(sig *types.Type) bool {
	return sig.Recv() == nil && (!sig.IsVariadic() || stringList(sig.Param(sig.NumParams()-1).Type)) && sig.NumResults() == 1 && sig.Result(0).Sym == nil && sig.Result(0).Type.IsString()
}

func ownsString(fn *ir.Func) bool {
	return fn != nil && typecheck.Target.OwnershipSummaries[fn].Result == freshResult && freshStringType(fn.Type())
}

func stringRelayType(sig *types.Type) bool {
	return freshStringType(sig) && sig.NumParams() == 1 && types.Identical(sig.Param(0).Type, sig.Result(0).Type)
}

// A direct return of the sole data parameter preserves both words of
// the header. No other code in the function can retain a copy.
func stringRelayBody(fn *ir.Func) bool {
	sig := fn.Type()
	i := firstDataParam(fn)
	if fn.Sym().Linkname != "" || fn.OClosure != nil || fn.Wrapper() || len(fn.Body) != 1 ||
		!freshStringType(sig) || sig.NumParams() != i+1 || !types.Identical(sig.Param(i).Type, sig.Result(0).Type) {
		return false
	}
	p, ok := singleReturn(fn.Body[0]).(*ir.Name)
	return ok && p == sig.Param(i).Nname && p.Class == ir.PPARAM && p.Curfn == fn && !p.Addrtaken() && !ir.IsBlank(p)
}

func recordStringRelay(pkg *ir.Package, fn *ir.Func) {
	if concreteBody(fn) && stringRelayBody(fn) {
		saveSummary(pkg, fn, ir.OwnershipSummary{Result: firstParamResult})
	}
}

// Only a named input can be the source of a tracked loan.
func stringRelay(call *ir.CallExpr) *ir.Name {
	fn := directTarget(call)
	if fn == nil || len(call.Init()) != 0 || call.GoDefer || call.IsDDD || call.DeferAt != nil {
		return nil
	}
	i := firstDataParam(fn)
	if len(call.Args) != i+1 {
		return nil
	}
	if fn.Type().HasShape() {
		// Check the instantiated body in this package. An exported
		// summary for a concrete function cannot certify a shared shape.
		// The normal call checker verifies the hidden dictionary.
		if !shapeFunction(fn.Type()) || !stringRelayBody(fn) || !types.Identical(call.Args[i].Type(), call.Type()) {
			return nil
		}
	} else if !stringRelayType(fn.Type()) || typecheck.Target.OwnershipSummaries[fn].Result != firstParamResult {
		return nil
	}
	x, _ := call.Args[i].(*ir.Name)
	return x
}

// Checked concatenation gives even a single nonempty operand
// independent storage. Construct it after type checking so the empty
// operand cannot be folded away.
func copyString(v ir.Node) ir.Node {
	copy := ir.NewAddStringExpr(v.Pos(), ir.Nodes{v, ir.NewString(v.Pos(), "")})
	copy.SetType(v.Type())
	copy.SetTypecheck(1)
	return copy
}

// A result may transfer only an entire snapshot. Returning a view could
// lose its allocation base or size. When a function returns either
// fresh storage or an input or literal, copy the latter on that path.
// The caller always receives one transferable snapshot.
func recordStringResults(pkg *ir.Package, funcs []*ir.Func) {
	// Prove callees before their callers. A cycle cannot certify itself.
	seen := make(map[*ir.Func]bool)
	var fresh func(*ir.Func) bool
	fresh = func(fn *ir.Func) bool {
		if ownedText(fn) != nil {
			return true
		}
		if fn == nil || seen[fn] || !concreteBody(fn) {
			return false
		}
		seen[fn] = true
		// A caller must know whether a tuple returns loans before
		// deciding which bindings require independent drop slots.
		ir.VisitList(fn.Body, func(n ir.Node) {
			if call, ok := n.(*ir.CallExpr); ok {
				if target := directTarget(call); target != nil && pkg.OwnershipSummaries[target].ErrorResult && tupleText(target.Type(), true, true) != nil {
					fresh(target)
				}
			}
		})
		ir.WithFunc(fn, func() {
			bindTextInputs(fn)
			bindTextUpdates(fn, fresh)
		})
		fact := pkg.OwnershipSummaries[fn]
		text := textResults(fn.Type().Results())
		if !freshStringType(fn.Type()) {
			text = tupleText(fn.Type(), fact.ErrorResult, true)
			if text == nil || fn.Sym().Linkname != "" || ir.IsIntrinsicSym(fn.Sym()) ||
				fact.Result != 0 || fact.Unwinds {
				return false
			}
		}
		if fn.Type().NumResults() > 1 {
			ir.WithFunc(fn, func() { bindBorrowedReturns(fn) })
		}
		var returns []*ir.ReturnStmt
		ir.VisitList(fn.Body, func(n ir.Node) {
			if r, ok := n.(*ir.ReturnStmt); ok {
				returns = append(returns, r)
			}
		})
		ir.WithFunc(fn, func() { bindTextResults(fn, text, returns, fresh) })
		if !explicitHeaderResults(fn, text, (*types.Type).IsString) {
			return false
		}
		if fact.ErrorResult {
			if i := errorStringSource(fn, returns); i >= 0 {
				fact.Result = stringViewResult
				fact.View = ir.OwnershipView{Source: i}
				saveSummary(pkg, fn, fact)
				return false
			}
		}
		// Don't edit any operand until every return has a proof. A failed
		// candidate may still have a valid borrowed result contract.
		var copies []*ir.Node
		owned := false
		for _, r := range returns {
			if len(r.Init()) != 0 || len(r.Results) != fn.Type().NumResults() {
				return false
			}
			if call, _ := returnedCall(fn, r); call != nil {
				target := directTarget(call)
				if !fresh(target) || pkg.OwnershipSummaries[target].ErrorResult != fact.ErrorResult {
					return false
				}
				owned = true
				continue
			}
			var moved ir.NameSet
			canStage := true
			for i, v := range r.Results {
				if !text.owns(i) {
					// Never stage a string ahead of a call, fault or receive.
					if len(v.Init()) != 0 || v.Op() != ir.ONAME && v.Op() != ir.OLITERAL && !scalar(v.Type()) {
						canStage = false
					}
					continue
				}
				if !canStage || len(v.Init()) != 0 {
					return false
				}
				root, copy, ok := textSource(pkg, fn, v, fresh)
				if !ok {
					return false
				}
				// A complete allocation can move once. Further aliases get
				// distinct storage while the original is still live.
				if copy || root != nil && moved.Has(root) {
					owned = owned || root != nil
					copies = append(copies, &r.Results[i])
					continue
				}
				if root != nil {
					moved.Add(root)
				}
				owned = true
			}
		}
		if !owned && (!fact.ErrorResult || len(returns) == 0) {
			return false
		}
		for _, slot := range copies {
			*slot = copyString(*slot)
		}
		fact.Result = freshResult
		saveSummary(pkg, fn, fact)
		fn.Pragma |= ir.Noinline
		return true
	}
	for _, fn := range funcs {
		fresh(fn)
		fact := pkg.OwnershipSummaries[fn]
		if fact.ErrorResult && fact.Result != freshResult && fact.Result != stringViewResult && tupleText(fn.Type(), true, true) != nil {
			reject(fn, "cannot establish independent storage for string results preceding error")
		}
	}
	recordRanges(pkg, funcs)
	for _, fn := range funcs {
		ir.WithFunc(fn, func() { lowerStringTemps(fn) })
	}
}

// textSource identifies complete snapshots that can be moved directly.
// An unnamed producer is evaluated once into a new owner. Inputs and
// static text must be copied if this function also returns owned storage.
func textSource(pkg *ir.Package, fn *ir.Func, v ir.Node, fresh func(*ir.Func) bool) (root *ir.Name, copy, ok bool) {
	if x, named := v.(*ir.Name); named {
		if x.Class == ir.PPARAM && x.Curfn == fn && !x.IsClosureVar() && !x.Addrtaken() {
			return nil, true, true
		}
		if as, ok := x.Defn.(*ir.AssignListStmt); ok && len(as.Rhs) > 1 {
			fresh(directTarget(resultInvocation(as.Rhs)))
		}
		root = stringOwner(fn, x)
		if root == nil {
			return nil, true, stringViewParent(x) != nil
		}
		if _, ok := root.Defn.(*ir.AssignListStmt); ok {
			return root, false, true
		}
		v = root.Defn.(*ir.AssignStmt).Y
	}
	switch v.Op() {
	case ir.OLITERAL:
		return nil, true, true
	case ir.OADDSTR, ir.OBYTES2STR, ir.ORUNES2STR:
		return root, false, true
	}
	// A substring can be read through its source but cannot be moved:
	// its address and length may describe only part of the allocation.
	// The ordinary view checker verifies its bounds and source lifetime.
	if src := stringSource(v); src != nil {
		return projectedOwner(fn, src, fresh), true, true
	}
	target := directTarget(v)
	if literalStringFunction(target) {
		return nil, true, true
	}
	// A non-retaining function with scalar arguments has no caller
	// storage to lend. Its ordinary result refers to static storage.
	if target != nil && target.Sym().Pkg != types.LocalPkg {
		fact, ok := pkg.OwnershipSummaries[target]
		if ok && fact.Result == 0 && !fact.ErrorResult && !fact.Unwinds && freshStringType(target.Type()) && scalarArguments(v.(*ir.CallExpr), target.Type()) {
			return nil, true, true
		}
	}
	return root, false, fresh(target)
}

// A projection of a local producer needs independent storage even
// when every other return is a borrow or literal. Each parent is an
// earlier local declaration. A borrowed parameter ends the search.
func projectedOwner(fn *ir.Func, x *ir.Name, fresh func(*ir.Func) bool) *ir.Name {
	for ; x != nil && x.Curfn == fn && x.Class == ir.PAUTO; x = stringViewParent(x) {
		switch as := x.Defn.(type) {
		case *ir.AssignStmt:
			if !as.Def || as.X != x || as.Y == nil {
				return nil
			}
			switch as.Y.Op() {
			case ir.OADDSTR, ir.OBYTES2STR, ir.ORUNES2STR:
				return x
			case ir.OCALLFUNC:
				if fresh(directTarget(as.Y)) {
					return x
				}
			}
		case *ir.AssignListStmt:
			if call := resultInvocation(as.Rhs); call != nil && fresh(directTarget(call)) && slices.Contains(tupleTextOwners(as), x) {
				return x
			}
		}
	}
	return nil
}

// A helper returning only literals or their substrings has no dynamic
// storage to transfer. Its own checker still verifies all slice bounds.
func literalStringFunction(fn *ir.Func) bool {
	if fn == nil || !concreteBody(fn) || !freshStringType(fn.Type()) {
		return false
	}
	return !ir.Any(fn, func(n ir.Node) bool {
		ret, ok := n.(*ir.ReturnStmt)
		if !ok {
			return false
		}
		if len(ret.Results) != 1 || len(ret.Init()) != 0 {
			return true
		}
		v := ret.Results[0]
		if s, ok := v.(*ir.SliceExpr); ok && s.Op() == ir.OSLICESTR {
			v = s.X
		}
		return !ir.IsConst(v, constant.String)
	})
}

// literalTextTuple rechecks the final body. The string slots in a
// literal tuple never introduce a loan or a cleanup obligation into
// the caller's allocation frame. Unnamed results prevent a deferred
// write from replacing a header after return evaluation.
func literalTextTuple(fn *ir.Func) bool {
	if !concreteBody(fn) || fn.Sym().Linkname != "" {
		return false
	}
	sig := fn.Type()
	text := tupleText(sig, false, false)
	fact, checked := typecheck.Target.OwnershipSummaries[fn]
	if !checked || text == nil || fact.Result != 0 || fact.ErrorResult || fact.Unwinds {
		return false
	}
	for _, f := range text {
		if f.Sym != nil || !f.Type.IsString() && !scalar(f.Type) {
			return false
		}
	}
	found := false
	bad := ir.Any(fn, func(n ir.Node) bool {
		ret, ok := n.(*ir.ReturnStmt)
		if !ok {
			return false
		}
		found = true
		if len(ret.Init()) != 0 || len(ret.Results) != len(text) {
			return true
		}
		for i, v := range ret.Results {
			if text.owns(i) && (len(v.Init()) != 0 || !ir.IsConst(v, constant.String)) {
				return true
			}
		}
		return false
	})
	return found && !bad
}

// Follow only immutable full-header copies. A view, even of the entire
// string, needs a separate proof of allocation base and size.
func stringOwner(fn *ir.Func, x *ir.Name) *ir.Name {
	for {
		if tuple, ok := x.Defn.(*ir.AssignListStmt); ok && x.Curfn == fn && slices.Contains(tupleTextOwners(tuple), x) {
			return x
		}
		as, ok := x.Defn.(*ir.AssignStmt)
		if !ok || !as.Def || as.X != x || as.Y == nil || len(as.Y.Init()) != 0 || x.Curfn != fn ||
			x.Class != ir.PAUTO || x.Addrtaken() || x.AutoTemp() || x.IsClosureVar() || !x.Type().IsString() {
			return nil
		}
		p, _ := as.Y.(*ir.Name)
		if call, ok := as.Y.(*ir.CallExpr); ok {
			p = stringRelay(call)
		}
		if p == nil {
			return x
		}
		x = p
	}
}

// Bind a temporary owner where its expression is evaluated. A print
// consumes its operand immediately, a return transfers the result, and
// a range borrows the array until the loop exits. Each uses the normal
// block cleanup rules, including for breaks and early returns.
func lowerStringTemps(fn *ir.Func) {
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		var operand *ir.Node
		switch x := n.(type) {
		case *ir.GoDeferStmt:
			return n
		case *ir.RangeStmt:
			if listCall(x.X) != nil && listRangeDecls(x) {
				// Lower nested loops before wrapping this one.
				ir.EditChildrenWithHidden(n, edit)
				operand = &x.X
			}
		case *ir.ReturnStmt:
			if ownedTextTuple(fn) {
				if call, _ := returnedCall(fn, x); call != nil && ownedTextTuple(directTarget(call)) {
					return bindTextReturn(fn, x)
				}
			}
			if text := ownedText(fn); text != nil {
				var slots []*ir.Node
				last := len(text) - 1
				for !text.owns(last) {
					last--
				}
				for i, v := range x.Results[:last+1] {
					if !text.owns(i) {
						if v.Op() != ir.ONAME && v.Op() != ir.OLITERAL {
							slots = append(slots, &x.Results[i])
						}
						continue
					}
					if v.Op() == ir.ONAME {
						continue
					}
					// Expose the borrow feeding a snapshot to the same
					// lifetime analysis as an explicit local declaration.
					if add, ok := v.(*ir.AddStringExpr); ok && len(add.List) == 2 && ir.IsConst(add.List[1], constant.String) {
						for j, arg := range add.List {
							if arg.Op() != ir.ONAME && stringSource(arg) != nil {
								slots = append(slots, &add.List[j])
							}
						}
					}
					slots = append(slots, &x.Results[i])
				}
				if len(slots) != 0 {
					return ir.NewBlockStmt(n.Pos(), append(stageSlots(fn, slots, nil), n))
				}
			} else if len(x.Results) == 1 && returnsList(fn) && listCall(x.Results[0]) != nil && len(x.Init()) == 0 {
				operand = &x.Results[0]
			}
		case *ir.CallExpr:
			if (x.Op() == ir.OPRINT || x.Op() == ir.OPRINTLN) && len(x.Init()) == 0 && !x.GoDefer {
				if slots := printOperands(x.Args); len(slots) == 1 {
					operand = slots[0]
				} else if len(slots) > 1 {
					return ir.NewBlockStmt(n.Pos(), append(stageSlots(fn, slots, nil), n))
				}
			}
		}
		if operand != nil {
			v := *operand
			as := ir.NewAssignStmt(v.Pos(), nil, v)
			*operand = bindOwnerSlot(fn, as, v.Type())
			return ir.NewBlockStmt(n.Pos(), ir.Nodes{typecheck.Stmt(as), n})
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	for i, n := range fn.Body {
		fn.Body[i] = edit(n)
	}
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || !as.Def || as.Y == nil || !declarationsOnly(as.Init()) {
			return nil
		}
		slots := textOperands(as.Y)
		if len(slots) == 0 {
			return nil
		}
		return append(stageSlots(fn, slots, nil), as)
	})
}

// Evaluate nested owners once, from left to right, before binding
// their consumer. Each intermediate has a lexical drop site. A sibling
// with its own evaluation order must stay in the original expression.
// Plan the complete binding before changing any argument.
func textOperands(v ir.Node) []*ir.Node {
	if len(v.Init()) != 0 {
		return nil
	}
	var args ir.Nodes
	switch n := v.(type) {
	case *ir.AddStringExpr:
		args = n.List
	case *ir.CallExpr:
		if !ownsString(directTarget(n)) || n.GoDefer || n.DeferAt != nil || len(n.KeepAlive) != 0 || len(n.Fun.Init()) != 0 {
			return nil
		}
		args = n.Args
	default:
		return nil
	}
	var slots []*ir.Node
	for i, a := range args {
		if len(a.Init()) != 0 {
			return nil
		}
		if a.Op() == ir.OADDSTR || ownsString(directTarget(a)) {
			slots = append(slots, textOperands(a)...)
			slots = append(slots, &args[i])
			continue
		}
		if a.Op() == ir.OLITERAL {
			continue
		}
		x, ok := a.(*ir.Name)
		if !ok || x.Class != ir.PAUTO && x.Class != ir.PPARAM || x.Addrtaken() || x.IsClosureVar() {
			return nil
		}
	}
	return slots
}

// Bind temporary strings in argument order, keeping preceding index
// checks in front of each allocation. Do not move an ordinary read
// ahead of a later call, receive or initializer.
func printOperands(args ir.Nodes) []*ir.Node {
	// Stage direct calls together in source order. Constants and
	// unaddressed locals can stay in place across intervening calls.
	var calls []*ir.Node
	var owned bool
	// Walk eager operations only. A conditional operand or a fault
	// would need a separate evaluation point and cleanup path.
	var collect func(*ir.Node) bool
	collect = func(slot *ir.Node) bool {
		v := *slot
		if len(v.Init()) != 0 {
			return false
		}
		if fn := directTarget(v); fn != nil && fn.Type().NumResults() == 1 && copyValue(fn.Type().Result(0).Type) {
			owned = owned || ownsString(fn)
			calls = append(calls, slot)
			return true
		}
		switch x := v.(type) {
		case *ir.Name:
			return (x.Class == ir.PAUTO || x.Class == ir.PPARAM) && !x.Addrtaken() && !x.IsClosureVar()
		case *ir.UnaryExpr:
			if x.Op() == ir.OLEN && x.X.Type().IsString() {
				return collect(&x.X)
			}
		}
		return (scalar(v.Type()) || v.Type().IsString()) && eagerOperands(v, collect)
	}
	for i := range args {
		if !collect(&args[i]) {
			calls = nil
			break
		}
	}
	if owned && len(calls) != 0 {
		return calls
	}

	for _, v := range args {
		if v.Op() != ir.OBYTES2STR && v.Op() != ir.ORUNES2STR && v.Op() != ir.OADDSTR && !ownsString(directTarget(v)) {
			continue
		}
		if len(args) == 1 {
			return []*ir.Node{&args[0]}
		}
		var slots []*ir.Node
		for i, arg := range args {
			if ir.Any(arg, func(n ir.Node) bool {
				_, call := n.(*ir.CallExpr)
				return call || n.Op() == ir.ORECV || n.Op() == ir.OCOPY || len(n.Init()) != 0
			}) {
				return nil
			}
			if arg.Op() != ir.ONAME && arg.Op() != ir.OLITERAL {
				slots = append(slots, &args[i])
			}
		}
		return slots
	}
	return nil
}
