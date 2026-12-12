// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A releasePlan records a source acquisition independently of the heap list
// used to insert cleanup. A top-level owner that is never moved must be
// released on exactly the normal exits dominated by its definition.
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
		if !ok || p.Class != ir.PAUTO || p.Defn != as || !pointer(p.Type()) {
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
	lowered bool
	problem string
	at      ir.Node
	exits   int // reachable normal exits after acquisition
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
	case owned:
		if a.lowered {
			a.fail(n, "missing release")
		}
		a.exits++
	case released:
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
			} else if i+1 < len(list) && borrowRuntimeCall(list[i+1]) == "ownershipFree" && a.validFree(list[i+1].(*ir.CallExpr)) {
				a.fail(list[i+1], "duplicate release")
			} else if !(top && i+1 == len(list)) && !(i+1 < len(list) && list[i+1].Op() == ir.ORETURN) {
				a.fail(n, "release before exit")
			}
			state = released
			continue
		}
		state = a.stmt(n, state)
	}
	return state
}

func (a *releaseAudit) validFree(call *ir.CallExpr) bool {
	sig := call.Fun.Type()
	return len(call.Init()) == 0 && len(call.Args) == 2 && call.Args[0] == a.owner &&
		sig.NumParams() == 2 && sig.NumResults() == 0 && types.Identical(sig.Param(0).Type, a.owner.Type()) &&
		sig.Param(1).Type.IsUintptr() && call.Args[1].Type().IsUintptr() && len(call.Args[1].Init()) == 0 &&
		bound(call.Args[1], -1) == a.owner.Type().Elem().Size()
}

func (a *releaseAudit) stmt(n ir.Node, state releaseState) releaseState {
	// Declarations attached to := and scalar if initializers run first.
	for _, init := range n.Init() {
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
	case *ir.AssignOpStmt:
		a.expr(n.X, state)
		a.expr(n.Y, state)
	case *ir.BlockStmt:
		return a.list(n.List, state, false)
	case *ir.IfStmt:
		a.expr(n.Cond, state)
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
		if state == released && len(n.Init()) != 0 {
			a.fail(n, "return initializer after release")
		}
		for _, v := range n.Results {
			if state == released {
				tmp, ok := v.(*ir.Name)
				if !ok || !tmp.AutoTemp() {
					a.fail(v, "return value evaluated after release")
				}
			}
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
	if n.Op() == ir.OPRINT || n.Op() == ir.OPRINTLN || borrowRuntimeCall(n) == "ownershipWrite" {
		if len(n.Args) != 1 || !ir.IsConst(n.Args[0], constant.String) || len(n.Args[0].Init()) != 0 {
			a.fail(n, "unexpected print operand")
		}
		return
	}
	f, ok := n.Fun.(*ir.Name)
	if n.Op() != ir.OCALLFUNC || !ok || f.Class != ir.PFUNC || f.Sym().Pkg == ir.Pkgs.Runtime ||
		n.Type() != nil && !scalar(n.Type()) {
		a.fail(n, "unexpected call")
		return
	}
	for _, arg := range n.Args {
		a.expr(arg, state)
	}
}
