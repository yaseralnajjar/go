// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// An exported decoder or encoder often starts with _ = b[k] to ensure
// that all later reads or writes fit. Make that an obligation of every
// caller. A successful call needs at least k+1 elements, even when the
// caller has reserved more space in the backing array.
func recordPrefix(pkg *ir.Package, fn *ir.Func) {
	if !concreteDeclaration(fn) || !prefixCandidate(fn) || fn.Type().Recv() == nil && !types.IsExported(fn.Sym().Name) {
		return
	}
	as, ok := fn.Body[0].(*ir.AssignStmt)
	if !ok || as.Def || !ir.IsBlank(as.X) || len(as.Init()) != 0 {
		return
	}
	idx, ok := as.Y.(*ir.IndexExpr)
	if !ok || idx.Op() != ir.OINDEX || len(idx.Init()) != 0 || len(idx.Index.Init()) != 0 || idx.X != fn.Type().Param(0).Nname {
		return
	}
	k := bound(idx.Index, -1)
	if k < 0 || k >= maxOwnedBytes/idx.Type().Size() {
		return
	}
	fact := pkg.OwnershipSummaries[fn]
	fact.MinLength = uint64(k + 1)
	fact.WordOrder = wordOrder(fn, fact.MinLength)
	saveSummary(pkg, fn, fact)
}

// A receiver and a generic dictionary precede the explicit arguments.
func prefixArgument(fn *ir.Func) int {
	return fn.Type().NumRecvs() + firstDataParam(fn)
}

// panicPrefix recognizes exactly the inputs excluded by a pure leading
// length check. A lower bound on the success edge alone is insufficient:
// len(x) != k also excludes inputs longer than k.
func panicPrefix(stmt ir.Node, x *ir.Name) int64 {
	guard, ok := stmt.(*ir.IfStmt)
	if !ok || len(guard.Init()) != 0 || len(guard.Else) != 0 || len(guard.Body) != 1 {
		return 0
	}
	b, ok := guard.Cond.(*ir.BinaryExpr)
	if !ok || len(b.Init()) != 0 || len(b.X.Init()) != 0 || len(b.Y.Init()) != 0 {
		return 0
	}
	v, op, k := limitOperands(b)
	if !currentLength(v, x) || !(op == ir.OLT || op == ir.OLE || op == ir.OEQ && k == 0) {
		return 0
	}
	fail, ok := guard.Body[0].(*ir.UnaryExpr)
	if !ok || fail.Op() != ir.OPANIC || len(fail.Init()) != 0 {
		return 0
	}
	msg, ok := fail.X.(*ir.ConvExpr)
	if !ok || msg.Op() != ir.OCONVIFACE || len(msg.Init()) != 0 || !ir.IsConst(msg.X, constant.String) || len(msg.X.Init()) != 0 {
		return 0
	}
	_, _, n := lengthLimit(x, op, k)
	return n
}

// In the final package every caller must prove the entry requirement.
// Keep the original panic for recoverable calls and library boundaries,
// where a short argument can have observable behavior.
func recordPanicPrefix(pkg *ir.Package, fn *ir.Func) bool {
	if len(fn.Body) < 2 || fn.Body[0].Op() != ir.OIF || !prefixSignature(fn) || !privateHelper(fn) {
		return false
	}
	fact := pkg.OwnershipSummaries[fn]
	if requiresContract(fact) || fact.Result != 0 || fact.Unwinds || fact.ErrorResult {
		return false
	}
	x, ok := fn.Type().Param(firstDataParam(fn)).Nname.(*ir.Name)
	if !ok || x.Class != ir.PPARAM || x.Curfn != fn || x.Addrtaken() {
		return false
	}
	n := panicPrefix(fn.Body[0], x)
	if n == 0 || n > maxOwnedBytes/x.Type().Elem().Size() || ir.Reassigned(x) {
		return false
	}
	fact.MinLength = uint64(n)
	saveSummary(pkg, fn, fact)
	fn.Body = fn.Body[1:]
	return true
}

// A decoder wrapper that forwards its sole slice unchanged needs the
// same proof as its callee. Visit callees first so a chain of wrappers
// gets the contract independently of source order. A conditional call
// or a transformed argument needs a separate proof at the call site.
func forwardPrefixes(pkg *ir.Package, local, protected map[*ir.Func]bool) {
	closed := types.LocalPkg.Name == "main"
	if !closed && !hasContract(pkg) {
		return
	}
	ir.VisitFuncsBottomUp(pkg.Funcs, func(group []*ir.Func, recursive bool) {
		if recursive {
			return
		}
		for _, fn := range group {
			sig := fn.Type()
			if !concreteBody(fn) && !(closed && local[fn] && recoveryShape(fn)) {
				continue
			}
			if closed && local[fn] && !protected[fn] && recordPanicPrefix(pkg, fn) {
				continue
			}
			first := firstDataParam(fn)
			if sig.NumParams() != first+1 || sig.NumResults() != 1 {
				continue
			}
			if decoderSignature(fn) {
				recordDecoderPrefix(pkg, fn)
				continue
			}
			if len(fn.Body) != 1 || !prefixSignature(fn) {
				continue
			}
			ret, ok := fn.Body[0].(*ir.ReturnStmt)
			if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 {
				continue
			}
			call, ok := ret.Results[0].(*ir.CallExpr)
			if !ok || call.Op() != ir.OCALLFUNC || len(call.Init()) != 0 || call.GoDefer {
				continue
			}
			name := ir.StaticCalleeName(call.Fun)
			if name == nil || name.Func == nil {
				continue
			}
			i := prefixArgument(name.Func)
			if len(call.Args) != i+1 || call.Args[i] != sig.Param(first).Nname {
				continue
			}
			if callee := pkg.OwnershipSummaries[name.Func]; callee.MinLength != 0 {
				fact := pkg.OwnershipSummaries[fn]
				fact.MinLength = callee.MinLength
				if callee.WordOrder != 0 && fn.Pragma == 0 && fn.Sym().Linkname == "" && wordSignature(fn, fact.MinLength) && wordCall(call, name.Func) {
					fact.WordOrder = callee.WordOrder
				}
				saveSummary(pkg, fn, fact)
			}
		}
	})
}

// A decoder returns a fresh allocation or a pointer-free record while
// borrowing a single input slice. Neither can relay the input pointer.
func decoderSignature(fn *ir.Func) bool {
	sig := fn.Type()
	if sig.Recv() != nil || sig.IsVariadic() || sig.HasShape() || sig.NumParams() != 1 || sig.NumResults() != 1 {
		return false
	}
	if !freshPointerType(sig) && !smallAggregate(sig.Result(0).Type) {
		return false
	}
	x := sig.Param(0)
	return borrowFormal(x) && view(x.Type) && scalar(x.Type.Elem())
}

// Infer a precondition only from an unconditional leading expression.
// In particular, a conditional read must not require a longer input on
// the other branch. Normal call checking still verifies every operand.
func recordDecoderPrefix(pkg *ir.Package, fn *ir.Func) {
	fact := pkg.OwnershipSummaries[fn]
	if fact.Result != 0 || fact.MinLength != 0 || fact.Stride != 0 || fact.Unwinds || fact.FrozenRow {
		return
	}
	x, ok := fn.Type().Param(0).Nname.(*ir.Name)
	if !ok || x.Addrtaken() || ir.Reassigned(x) {
		return
	}
	var value ir.Node
	switch stmt := fn.Body[0].(type) {
	case *ir.AssignStmt:
		if !stmt.Def || stmt.Y == nil || recordLocal(fn, stmt) == nil {
			return
		}
		value = stmt.Y
	case *ir.ReturnStmt:
		if len(stmt.Results) != 1 {
			return
		}
		value = stmt.Results[0]
	default:
		return
	}
	for _, init := range fn.Body[0].Init() {
		if init.Op() != ir.ODCL || len(init.Init()) != 0 {
			return
		}
	}
	if n := decoderPrefix(pkg, x, value); n != 0 {
		fact.MinLength = n
		saveSummary(pkg, fn, fact)
	}
}

// The required prefix for a record is the longest prefix needed by
// any field. A constant suffix contributes its offset plus the callee's
// width, measured in elements. Never infer a bound from spare capacity.
func decoderPrefix(pkg *ir.Package, x *ir.Name, value ir.Node) uint64 {
	if len(value.Init()) != 0 {
		return 0
	}
	switch v := value.(type) {
	case *ir.CompLitExpr:
		if !smallAggregate(v.Type()) {
			return 0
		}
		var need uint64
		for _, item := range v.List {
			if len(item.Init()) != 0 {
				return 0
			}
			switch field := item.(type) {
			case *ir.StructKeyExpr:
				item = field.Value
			case *ir.KeyExpr:
				item = field.Value
			}
			need = max(need, decoderPrefix(pkg, x, item))
		}
		return need
	case *ir.CallExpr:
		if v.Op() != ir.OCALLFUNC || v.GoDefer || len(v.Fun.Init()) != 0 {
			return 0
		}
		name := ir.StaticCalleeName(v.Fun)
		if name == nil || name.Func == nil {
			return 0
		}
		// Every argument of a direct call is evaluated, including
		// nested decoders whose results are passed on by value.
		if !wordCall(v, name.Func) || pkg.OwnershipSummaries[name.Func].MinLength == 0 {
			var need uint64
			for _, arg := range v.Args {
				need = max(need, decoderPrefix(pkg, x, arg))
			}
			return need
		}
		need := pkg.OwnershipSummaries[name.Func].MinLength
		arg := v.Args[name.Func.Type().NumRecvs()]
		if arg == x {
			return need
		}
		s, ok := arg.(*ir.SliceExpr)
		if !ok || s.Op() != ir.OSLICE || s.X != x || s.High != nil || s.Max != nil || len(s.Init()) != 0 {
			return 0
		}
		lo := bound(s.Low, 0)
		limit := uint64(maxOwnedBytes / x.Type().Elem().Size())
		if lo >= 0 && need <= limit && uint64(lo) <= limit-need {
			return uint64(lo) + need
		}
	}
	return 0
}

func validPrefix(fn *ir.Func, fact ir.OwnershipSummary) bool {
	if decoderSignature(fn) {
		if freshPointerType(fn.Type()) {
			if fact.Result != freshResult {
				return false
			}
		} else if fact.Result != 0 {
			return false
		}
		return fact.WordOrder == 0 && fact.MinLength <= uint64(maxOwnedBytes/fn.Type().Param(0).Type.Elem().Size())
	}
	if fact.Result == freshResult {
		return false
	}
	if fact.WordOrder != 0 && (fact.WordOrder > bigEndian || !wordSignature(fn, fact.MinLength) || !readsParam(fact.ReadOnly, fn.Type().NumRecvs())) {
		return false
	}
	return prefixCandidate(fn) && fact.MinLength <= uint64(maxOwnedBytes/fn.Type().Param(0).Type.Elem().Size())
}

func prefixCandidate(fn *ir.Func) bool {
	sig := fn.Type()
	if sig.Recv() != nil {
		if !supportedMethod(fn) {
			return false
		}
	}
	return !sig.HasShape() && prefixSignature(fn)
}

func prefixSignature(fn *ir.Func) bool {
	sig := fn.Type()
	first := firstDataParam(fn)
	if sig.IsVariadic() || sig.NumParams() <= first || !scalarResults(sig) {
		return false
	}
	x := sig.Param(first)
	return borrowFormal(x) && view(x.Type) && scalar(x.Type.Elem())
}

// Keep a check in the actual entry as well. Even an invalid caller
// cannot enter the body with a short slice. The original bounds hint
// and later constant indices can then use the same length fact.
func (c *checker) prefixGuard() ir.Node {
	fn := c.fn
	if width := typecheck.Target.OwnershipSummaries[fn].Stride; width != 0 {
		dst, src := fn.Type().Param(0).Nname.(*ir.Name), fn.Type().Param(1).Nname.(*ir.Name)
		c.lengthOrder = append(c.lengthOrder, lengthPair{short: src, long: dst, rate: int64(width)})
		return strideGuard(fn, width)
	}
	n := typecheck.Target.OwnershipSummaries[fn].MinLength
	if n == 0 {
		return nil
	}
	p := fn.Type().Param(firstDataParam(fn)).Nname.(*ir.Name)
	c.requireLength(p, int64(n))
	return guardPrefix(fn.Body[0].Pos(), p, n)
}
func guardPrefix(pos src.XPos, p *ir.Name, n uint64) ir.Node {
	length := typecheck.Expr(ir.NewUnaryExpr(pos, ir.OLEN, p))
	short := ir.NewBinaryExpr(pos, ir.OLT, length, ir.NewInt(pos, int64(n)))
	trap := typecheck.Call(pos, typecheck.LookupRuntime("ownershipFatal"), nil, false)
	return typecheck.Stmt(ir.NewIfStmt(pos, short, ir.Nodes{trap}, nil))
}

func requiresContract(fact ir.OwnershipSummary) bool {
	return fact.MinLength != 0 || fact.Stride != 0 || fact.IntRange != nil || fact.View.Window != [2]int{}
}

type contractProof struct {
	target   *ir.Func
	argument ir.Node
	source   ir.Node
	operand  ir.Node
	text     ir.Node
	window   [2]ir.Node
	controls ir.Nodes
}

type contractCalls map[*ir.CallExpr]contractProof

func (c *checker) checkPrefix(call *ir.CallExpr, fn *ir.Func, n uint64, deferred bool) {
	i := prefixArgument(fn)
	if deferred || len(call.Args) <= i || c.minimumLength(call.Args[i]) < int64(n) {
		reject(call, "cannot prove required slice length for direct call")
		return
	}
	c.contractCalls[call] = contractProof{target: fn, argument: call.Args[i]}
}

// Account for references introduced by lowering too. A stored function,
// callback, implicit wrapper or changed argument must never bypass a proof
// for a direct call.
func (calls contractCalls) verify(pkg *ir.Package) {
	if !hasContract(pkg) {
		return
	}
	var records receiverProof
	var visit func(ir.Node, ir.Node) bool
	visit = func(n, parent ir.Node) bool {
		var fn *ir.Func
		switch x := n.(type) {
		case *ir.Name:
			if x.Class == ir.PFUNC {
				fn = x.Func
			}
		case *ir.SelectorExpr:
			if x.Op() == ir.OMETHEXPR {
				if name := ir.MethodExprName(x); name != nil {
					fn = name.Func
				}
			}
		}
		fact, ok := pkg.OwnershipSummaries[fn]
		if fn != nil {
			call, direct := parent.(*ir.CallExpr)
			if !direct || call.Op() != ir.OCALLFUNC || call.Fun != n {
				call = nil
			}
			if fact.StaticReceiver && call == nil {
				reject(parent, "static receiver requires a direct call")
			} else {
				records.record(fn, call, fact.StaticReceiver)
			}
			if ok && (requiresContract(fact) || len(descriptorLimits(fn)) != 0) &&
				(call == nil || !calls[call].matches(fn, fact, call.Args)) {
				reject(parent, "argument contract requires a verified direct call")
			}
		}
		return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return visit(child, n) })
	}
	for _, fn := range pkg.Funcs {
		for _, stmt := range fn.Body {
			visit(stmt, fn)
		}
	}
	records.verify(pkg)
}

// Every checked operand must survive lowering. A fixed-rate writer
// needs both slice headers. A bounded encoder may require an integer
// argument or a string length within a specified interval.
func (p contractProof) matches(fn *ir.Func, fact ir.OwnershipSummary, args ir.Nodes) bool {
	if limits := descriptorLimits(fn); len(limits) != 0 || len(p.controls) != 0 {
		if p.target != fn || len(limits) != len(p.controls) || !fact.ErrorResult || requiresContract(fact) {
			return false
		}
		for i, r := range limits {
			if r.Param >= len(args) || p.controls[i] != args[r.Param] {
				return false
			}
		}
		return true
	}
	if v := fact.View; v.Window != [2]int{} {
		return p.target == fn && fact.Result == viewResult && fact.MinLength == 0 && fact.Stride == 0 && fact.IntRange == nil &&
			matchesInterval(fn, v, args, p.window) && p.argument == args[v.Source]
	}
	if p.target != fn || (fact.IntRange == nil) != (p.operand == nil) || (fact.IntRange != nil && fact.IntRange.Length != 0) != (p.text != nil) {
		return false
	}
	if fact.Stride != 0 {
		return fact.IntRange == nil && fact.MinLength == 0 && len(args) == 2 && p.argument == args[0] && p.source == args[1]
	}
	i := prefixArgument(fn)
	if r := fact.IntRange; r != nil {
		if r.Length < 0 || r.Length > len(args) || r.Length > 0 && p.text != args[r.Length-1] {
			return false
		}
		if r.Param < 0 || r.Param >= len(args) || p.operand != args[r.Param] {
			return false
		}
	}
	if p.source != nil || (fact.MinLength == 0) != (p.argument == nil) {
		return false
	}
	return fact.MinLength == 0 || i < len(args) && p.argument == args[i]
}

func hasContract(pkg *ir.Package) bool {
	for fn, fact := range pkg.OwnershipSummaries {
		if fact.StaticReceiver || requiresContract(fact) || len(descriptorLimits(fn)) != 0 {
			return true
		}
	}
	return false
}

// A writer borrows an unchanged header. Its required length covers
// both its own stores and those delegated to callees. A delegated
// requirement already holds at the call boundary: the callee cannot
// turn a short argument into a recoverable failure.
type writerPrefix struct {
	width     uint64
	delegates bool
}

type writerPlan map[*ir.Func]writerPrefix

// Discover requirements bottom up before choosing the failure ABI.
// Publish them only after resolving all explicit and implicit exits.
func planWriters(pkg *ir.Package) writerPlan {
	writers := make(writerPlan)
	ir.VisitFuncsBottomUp(pkg.Funcs, func(group []*ir.Func, recursive bool) {
		if recursive {
			return
		}
		for _, fn := range group {
			if !concreteBody(fn) || !prefixCandidate(fn) {
				continue
			}
			fact := pkg.OwnershipSummaries[fn]
			if requiresContract(fact) || fact.Unwinds || fact.Result != 0 {
				continue
			}
			if prefix := writers.infer(pkg, fn); prefix.width != 0 {
				writers[fn] = prefix
			}
		}
	})
	return writers
}

func (writers writerPlan) declare(pkg *ir.Package) {
	for fn, prefix := range writers {
		fact := pkg.OwnershipSummaries[fn]
		if !fact.Unwinds {
			fact.MinLength = prefix.width
			saveSummary(pkg, fn, fact)
		}
	}
}

func (writers writerPlan) infer(pkg *ir.Package, fn *ir.Func) writerPrefix {
	p, ok := fn.Type().Param(0).Nname.(*ir.Name)
	if !ok || p.Addrtaken() || ir.Reassigned(p) {
		return writerPrefix{}
	}
	var prefix writerPrefix
	var writes bool
	var invalid func(ir.Node, ir.Node, ir.Node) bool
	invalid = func(n, parent, outer ir.Node) bool {
		if n != p {
			if n.Op() == ir.ODEFER {
				return true
			}
			return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return invalid(child, n, parent) })
		}
		switch use := parent.(type) {
		case *ir.IndexExpr:
			// Also allow the explicit bounds hints preceding a store.
			as, ok := outer.(*ir.AssignStmt)
			if !ok || use.Op() != ir.OINDEX || use.X != p || as.X != use && !(ir.IsBlank(as.X) && as.Y == use) {
				return true
			}
			i := bound(use.Index, -1)
			if i < 0 || i >= maxOwnedBytes/use.Type().Size() {
				return true
			}
			prefix.width = max(prefix.width, uint64(i+1))
			writes = writes || as.X == use
		case *ir.CallExpr:
			target := staticTarget(use)
			if target == nil || use.GoDefer {
				return true
			}
			i := target.Type().NumRecvs()
			if i >= len(use.Args) || use.Args[i] != p {
				return true
			}
			minLength := max(pkg.OwnershipSummaries[target].MinLength, writers[target].width)
			if minLength == 0 {
				return true
			}
			prefix.delegates = true
			prefix.width = max(prefix.width, minLength)
			// A wrapper can delegate the entire write. Do not impose
			// its callee's precondition on a path that skips the call.
			if len(fn.Body) == 1 && fn.Body[0] == use && len(use.Init()) == 0 && target.Type().NumResults() == 0 {
				writes = true
			}
		default:
			return true
		}
		return false
	}
	for _, stmt := range fn.Body {
		if invalid(stmt, nil, nil) {
			return writerPrefix{}
		}
	}
	if !writes {
		return writerPrefix{}
	}
	return prefix
}
