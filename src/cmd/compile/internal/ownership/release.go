// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A releasePlan records a source acquisition independently of the heap list
// used to insert cleanup. A top-level owner that is never moved must be
// released on exactly the exits dominated by its definition.
type releasePlan struct {
	owner   *ir.Name
	def     *ir.AssignStmt
	factory *ir.CallExpr
	callee  *ir.Name
}

func planRelease(fn *ir.Func) *releasePlan {
	var plan *releasePlan
	for _, stmt := range fn.Body {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok {
			continue
		}
		p, ok := as.X.(*ir.Name)
		if !ok || p.Class != ir.PAUTO || p.Curfn != fn || p.Defn != as || !pointer(p.Type()) {
			continue
		}
		call, ok := as.Y.(*ir.CallExpr)
		if !ok || call.Op() != ir.OCALLFUNC || plan != nil {
			return nil
		}
		f, ok := call.Fun.(*ir.Name)
		if !ok || f.Class != ir.PFUNC || f.Type().Recv() != nil {
			return nil
		}
		for _, param := range f.Type().Params() {
			if !scalar(param.Type) {
				return nil
			}
		}
		plan = &releasePlan{p, as, call, f}
	}
	if plan == nil || len(fn.ClosureVars) != 0 {
		return nil
	}
	for _, f := range fn.Type().RecvParamsResults() {
		if !scalar(f.Type) {
			return nil
		}
	}
	a := releaseAudit{releasePlan: plan}
	a.body(fn.Body)
	if a.problem != "" {
		return nil
	}
	return plan
}

type releaseState uint8

const (
	beforeBirth releaseState = iota
	owned
	released
	terminated
)

type releaseAudit struct {
	*releasePlan
	early        map[ir.Node]*ir.Name
	cancellation cancellationProof
	cancellable  bool
	signals      unwindPlan
	lowered      bool
	problem      string
	at           ir.Node
	exits        int // reachable normal exits after acquisition
}

func (a *releaseAudit) fail(n ir.Node, msg string) {
	if a.problem == "" {
		a.at, a.problem = n, msg
	}
}

func (a *releaseAudit) body(body ir.Nodes) {
	// A changed or deleted birth must not make the exit checks vacuous.
	births := 0
	for _, n := range body {
		if n == a.def {
			births++
		}
	}
	if births != 1 {
		a.fail(a.owner, "missing or repeated top-level acquisition")
		return
	}
	state := a.list(body, beforeBirth, true)
	a.exit(a.owner, state)
	if a.exits == 0 {
		a.fail(a.owner, "no reachable exit after acquisition")
	}
}

func (a *releaseAudit) exit(n ir.Node, state releaseState) {
	switch state {
	case released:
		a.exits++
	case owned:
		if a.lowered {
			a.fail(n, "missing release")
		}
		a.exits++
	}
}

func (a *releaseAudit) list(list ir.Nodes, state releaseState, top bool) releaseState {
	for i, n := range list {
		if state == terminated {
			if !a.lowered {
				// Lowering still visits dead source statements (including defers).
				// Their bookkeeping is outside this proof.
				a.fail(n, "unreachable source statement")
			}
			break
		}
		if a.problem != "" {
			break
		}
		if n == a.def && !top {
			a.fail(n, "acquisition outside function scope")
			break
		}
		if borrowRuntimeCall(n) == "ownershipFree" {
			if !a.lowered || !a.validFree(n.(*ir.CallExpr)) {
				a.fail(n, "invalid release call")
			} else if state != owned {
				a.fail(n, "release without a live owner")
			} else if a.early[n] == a.owner {
				// Check the entire suffix, including both arms of a
				// subsequent branch. No read can return to owned.
				state = released
				continue
			} else {
				a.releasedExit(n, list[:i], list[i+1:], top)
			}
			return terminated
		}
		state = a.stmt(n, state)
	}
	return state
}

// A release ends a live path. The only code allowed between it and the
// caller is a return of values that were evaluated before the release.
func (a *releaseAudit) releasedExit(drop ir.Node, prefix, tail ir.Nodes, top bool) {
	if top && len(tail) == 0 {
		a.exits++
		return
	}
	if len(tail) != 0 {
		if ret, ok := tail[0].(*ir.ReturnStmt); ok {
			if len(ret.Init()) != 0 {
				a.fail(ret, "return initializer after release")
				return
			}
			// An unwind status is a literal. It cannot observe the owner
			// or perform work after the release.
			if a.unwindResults(ret.Results) {
				a.exits++
				return
			}
			values := ret.Results
			if a.cancellable && cancelReturn(a.owner.Curfn, ret, false) {
				values = values[:len(values)-1]
			}
			for _, v := range values {
				tmp, ok := v.(*ir.Name)
				if !ok || !tmp.AutoTemp() || !scalar(tmp.Type()) {
					a.fail(v, "return value evaluated after release")
					return
				}
			}
			if len(values) != 0 && !stagedResults(prefix, values) {
				a.fail(ret, "return does not match staged values")
				return
			}
			a.exits++
			return
		}
		if borrowRuntimeCall(tail[0]) == "ownershipFree" {
			a.fail(tail[0], "duplicate release")
			return
		}
	}
	a.fail(drop, "release before exit")
}

// An exceptional return may follow the release directly. It can
// return only the failure bit and zero literals of the declared types.
// Every normal result must still be staged before the release.
func (a *releaseAudit) unwindResults(results ir.Nodes) bool {
	if len(results) == 0 {
		return false
	}
	flag := results[len(results)-1]
	if !ir.IsConst(flag, constant.Bool) || len(flag.Init()) != 0 {
		return false
	}
	fn := a.owner.Curfn
	if len(results) == 1 {
		return !a.signals.value(fn)
	}
	if !a.cancellable && !a.signals.value(fn) || len(results) != fn.Type().NumResults() || fn.Type().Result(len(results)-1).Type != types.Types[types.TBOOL] || !ir.BoolVal(flag) {
		return false
	}
	for i, v := range results[:len(results)-1] {
		if v.Op() != ir.OLITERAL || len(v.Init()) != 0 || !types.Identical(v.Type(), fn.Type().Result(i).Type) || !ir.IsZero(v) {
			return false
		}
	}
	return true
}

// Release plans exclude deferred calls. The result assignment must
// immediately precede the drop and supply exactly the returned temporaries.
func stagedResults(prefix, results ir.Nodes) bool {
	if len(prefix) == 0 {
		return false
	}
	switch save := prefix[len(prefix)-1].(type) {
	case *ir.AssignStmt:
		return len(results) == 1 && save.X == results[0] && save.Y != nil
	case *ir.AssignListStmt:
		return save.Op() == ir.OAS2 && slices.Equal(save.Lhs, results)
	}
	return false
}

func (a *releaseAudit) validFree(call *ir.CallExpr) bool {
	sig := call.Fun.Type()
	if len(call.Init()) != 0 || len(call.Args) != 2 || call.Args[0] != a.owner ||
		sig.NumParams() != 2 || sig.NumResults() != 0 || !types.Identical(sig.Param(0).Type, a.owner.Type()) ||
		!sig.Param(1).Type.IsUintptr() {
		return false
	}
	size := call.Args[1]
	if !ir.IsConst(size, constant.Int) || !size.Type().IsUintptr() || len(size.Init()) != 0 {
		return false
	}
	bytes, ok := constant.Uint64Val(size.Val())
	return ok && bytes == uint64(a.owner.Type().Elem().Size())
}

func (a *releaseAudit) stmt(n ir.Node, state releaseState) releaseState {
	// Declarations attached to := and scalar if initializers run first.
	for _, init := range n.Init() {
		// The checker hoists if initializers into a block before lowering.
		if !a.lowered && n.Op() == ir.OIF && init.Op() == ir.OAS2 {
			state = a.stmt(init, state)
			continue
		}
		// Lowering attaches fault checks to the statement they protect.
		// Reconstruct each failure edge and audit it with the same live
		// owner as the statement. Only the success path may continue.
		if a.lowered && a.signals[a.owner.Curfn] != nil {
			if guard, ok := init.(*ir.IfStmt); ok && failureGuard(guard) {
				state = a.stmt(guard, state)
				continue
			}
			if block, ok := init.(*ir.BlockStmt); ok && len(block.Init()) == 0 {
				if as := a.signals.checkedValue(block); as != nil {
					state = a.checkedCall(block, as, state)
					continue
				}
			}
		}
		if init.Op() != ir.ODCL && init.Op() != ir.OAS {
			a.fail(init, "unsupported statement initializer")
			return state
		}
		state = a.stmt(init, state)
	}
	switch n := n.(type) {
	case *ir.Decl:
		if n.X != a.owner && !plain(n.X.Type()) {
			a.fail(n, "unsupported declaration")
		}
	case *ir.AssignStmt:
		if n == a.def {
			if state != beforeBirth || n.X != a.owner || n.Y != a.factory || a.factory.Fun != a.callee ||
				len(a.factory.Init()) != 0 {
				a.fail(n, "changed acquisition")
			}
			for _, arg := range a.factory.Args {
				a.expr(arg, state)
			}
			return owned
		}
		a.expr(n.X, state)
		a.expr(n.Y, state)
	case *ir.AssignListStmt:
		a.resultAssignment(n, state)
	case *ir.AssignOpStmt:
		a.expr(n.X, state)
		a.expr(n.Y, state)
	case *ir.BlockStmt:
		if a.lowered {
			if edge, ok := a.cancellation[n]; ok && edge.caller == a.owner.Curfn {
				if as := checkedSignal(n); as != nil && as.Rhs[0] == edge.call {
					return a.checkedCall(n, as, state)
				}
			}
			if as := a.signals.checkedValue(n); as != nil {
				return a.checkedCall(n, as, state)
			}
		}
		return a.list(n.List, state, false)
	case *ir.IfStmt:
		// Only a recorded suspension may introduce a runtime call here.
		// Check its argument in the pre-suspension state, then verify
		// both exits just as for a source branch.
		if edge, ok := a.cancellation[n]; ok && edge.caller == a.owner.Curfn && edge.call == n.Cond && edge.suspension() {
			for _, arg := range edge.call.(*ir.CallExpr).Args {
				a.expr(arg, state)
			}
		} else {
			a.expr(n.Cond, state)
		}
		left := a.list(n.Body, state, false)
		right := a.list(n.Else, state, false)
		if left == terminated {
			return right
		}
		if right != terminated && left != right {
			a.fail(n, "inconsistent owner at branch join")
		}
		return left
	case *ir.ReturnStmt:
		for _, v := range n.Results {
			a.expr(v, state)
		}
		a.exit(n, state)
		return terminated
	case *ir.CallExpr:
		a.call(n, state)
	default:
		a.fail(n, "unsupported control flow")
	}
	return state
}

// checkedValue verified the result slots and the immediate failure
// test. Audit the arguments and the cleanup on that edge separately.
func (a *releaseAudit) checkedCall(block *ir.BlockStmt, as *ir.AssignListStmt, state releaseState) releaseState {
	a.directCall(as.Rhs[0].(*ir.CallExpr), state)
	return a.stmt(block.List[1], state)
}

// A multiple-result assignment can read through the owner in call arguments.
// The call must finish before the results are copied to scalar variables.
func (a *releaseAudit) resultAssignment(n *ir.AssignListStmt, state releaseState) {
	if n.Op() != ir.OAS2 || len(n.Rhs) < 2 || len(n.Lhs) != len(n.Rhs) {
		a.fail(n, "unsupported assignment")
		return
	}
	// A scalar tuple is staged in parallel before releasing the owner.
	if a.lowered && resultCallInit(n.Rhs[0]) == nil {
		for i, dst := range n.Lhs {
			tmp, ok := dst.(*ir.Name)
			if !ok || !tmp.AutoTemp() || !scalar(tmp.Type()) || !types.Identical(tmp.Type(), n.Rhs[i].Type()) {
				a.fail(dst, "invalid temporary for staged return")
				return
			}
			a.expr(n.Rhs[i], state)
		}
		return
	}
	inner := resultCallInit(n.Rhs[0])
	holder, ok := n.Rhs[0].(*ir.ConvExpr)
	if inner == nil || !ok || holder.Op() != ir.OCONVNOP ||
		len(inner.Lhs) != len(n.Lhs) || len(inner.Init()) != len(n.Lhs) || len(inner.Rhs) != 1 {
		a.fail(n, "unsupported multiple-result initializer")
		return
	}
	call, ok := inner.Rhs[0].(*ir.CallExpr)
	if !ok || call.Op() != ir.OCALLFUNC || len(call.Init()) != 0 || call.Type() == nil || !call.Type().IsFuncArgStruct() ||
		call.Fun.Type().NumResults() != len(n.Rhs) || !scalarResults(call.Fun.Type()) {
		a.fail(n, "unexpected multiple-result call")
		return
	}
	for i, src := range n.Rhs {
		if i == 0 {
			src = holder.X
		}
		tmp, ok := src.(*ir.Name)
		decl, declared := inner.Init()[i].(*ir.Decl)
		dst, named := n.Lhs[i].(*ir.Name)
		if !ok || !tmp.AutoTemp() || !scalar(tmp.Type()) || tmp != inner.Lhs[i] ||
			!declared || decl.Op() != ir.ODCL || decl.X != tmp || len(decl.Init()) != 0 ||
			!named || !ir.IsBlank(dst) && !scalar(dst.Type()) {
			a.fail(n, "unsupported multiple-result storage")
			return
		}
	}
	a.directCall(call, state)
}

// Only scalar computations and pointer-free projections enter this proof.
// In particular, an address or slice of a projection could outlive the read.
func (a *releaseAudit) expr(n ir.Node, state releaseState) {
	if n == nil || a.problem != "" {
		return
	}
	if len(n.Init()) != 0 || n.Type() == nil || !plain(n.Type()) {
		a.fail(n, "unsupported expression")
		return
	}
	switch n.Op() {
	case ir.ODOTPTR, ir.ODEREF:
		if !ir.DoChildren(n, func(v ir.Node) bool { return v == a.owner }) {
			a.fail(n, "unexpected pointer operand")
		} else if state != owned {
			a.fail(n, "read without a live owner")
		}
	case ir.ONAME, ir.OLITERAL:
	case ir.OCALLFUNC:
		a.call(n.(*ir.CallExpr), state)
	case ir.ODOT, ir.OINDEX, ir.OCONV, ir.OCONVNOP, ir.ONEG, ir.ONOT, ir.OBITNOT, ir.OPLUS,
		ir.OANDAND, ir.OOROR, ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE,
		ir.OADD, ir.OSUB, ir.OMUL, ir.ODIV, ir.OMOD, ir.OLSH, ir.ORSH, ir.OAND, ir.OOR, ir.OXOR, ir.OANDNOT:
		ir.DoChildrenWithHidden(n, func(v ir.Node) bool {
			a.expr(v, state)
			return a.problem != ""
		})
	default:
		a.fail(n, "unsupported expression")
	}
}

func (a *releaseAudit) call(n *ir.CallExpr, state releaseState) {
	if n.Op() == ir.OPRINT || n.Op() == ir.OPRINTLN {
		if n.GoDefer || n.IsDDD || n.DeferAt != nil || n.RType != nil || len(n.KeepAlive) != 0 || n.Fun != nil {
			a.fail(n, "unexpected print metadata")
			return
		}
		for _, arg := range n.Args {
			if ir.IsConst(arg, constant.String) && len(arg.Init()) == 0 {
				continue
			}
			if !wordScalar(arg.Type()) {
				a.fail(arg, "unexpected print operand")
				return
			}
			a.expr(arg, state)
		}
		return
	}
	if n.Type() != nil && !scalar(n.Type()) {
		a.fail(n, "unexpected call result")
		return
	}
	a.directCall(n, state)
}

func (a *releaseAudit) directCall(n *ir.CallExpr, state releaseState) {
	f, ok := n.Fun.(*ir.Name)
	if n.Op() != ir.OCALLFUNC || !ok || f.Class != ir.PFUNC || f.Sym().Pkg == ir.Pkgs.Runtime {
		a.fail(n, "unexpected call")
		return
	}
	for _, arg := range n.Args {
		a.expr(arg, state)
	}
}
