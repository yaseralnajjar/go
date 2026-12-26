// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// LowerTailCalls reuses one frame for a checked descent. Run just before
// ordering, after the proofs over the original calls and all cleanup edits.
// Every back edge replaces exactly one call in the termination proof.
// Keep the ordinary stack guard unless we can remove the entire cycle.
func LowerTailCalls(fn *ir.Func) {
	if len(fn.Body) < 2 {
		return
	}
	// guardRecursion may put a scalar base case before the check.
	at := 0
	if fn.Body[0].Op() == ir.OIF {
		at = 1
	}
	check, ok := fn.Body[at].(*ir.CallExpr)
	if !ok || !plainRuntimeCall(check, "ownershipStackCheck", 0) {
		return
	}
	sig := fn.Type()
	if sig.NumRecvs() != 0 || sig.NumResults() != 1 || !wordScalar(sig.Result(0).Type) {
		return
	}
	p := tailPlan{fn: fn}
	for i, f := range sig.Params() {
		x, _ := f.Nname.(*ir.Name)
		if x == nil || x.Class != ir.PPARAM || x.Curfn != fn || x.Addrtaken() || ir.IsBlank(x) ||
			!tailValue(f.Type) &&
				!(i == 0 && x.Sym().Name == typecheck.LocalDictName) {
			return
		}
		p.params = append(p.params, x)
	}
	body := slices.Concat(fn.Body[:at], fn.Body[at+1:])
	if !p.scan(body) || len(p.edges) == 0 || len(p.leaves) == 0 {
		return
	}
	p.lower(body)
}

type tailPlan struct {
	fn     *ir.Func
	params ir.Nodes
	op     ir.Op
	edges  []tailEdge
	leaves []*ir.ReturnStmt
}

type tailEdge struct {
	slot *ir.Node
	call *ir.CallExpr
	term ir.Node
}

func tailValue(t *types.Type) bool {
	return wordScalar(t) || t.IsSlice() || t.IsString()
}

func (p *tailPlan) localName(x *ir.Name) bool {
	return x.Curfn == p.fn && !x.Addrtaken() && !x.IsClosureVar() &&
		(x.Class == ir.PPARAM || x.Class == ir.PAUTO && tailValue(x.Type()))
}

// Limit the frame to local values and borrowed headers. No call, capture,
// address of a local, store through an alias or outstanding drop can cross
// the jump. Retain the original initializers, guards and bounds checks.
func (p *tailPlan) local(n ir.Node) bool {
	return !ir.Any(n, func(n ir.Node) bool {
		if len(n.Init()) != 0 && n.Op() != ir.OAS {
			return true
		}
		switch n.Op() {
		case ir.ONAME:
			return !p.localName(n.(*ir.Name))
		case ir.OAS:
			x, ok := n.(*ir.AssignStmt).X.(*ir.Name)
			return !ok || x.Class != ir.PAUTO
		case ir.ODCL, ir.OLITERAL, ir.ONIL, ir.OCONV, ir.OCONVNOP, ir.OLEN, ir.OCAP,
			ir.OINDEX, ir.OSLICE, ir.OSLICE3, ir.OSLICESTR, ir.ODEREF,
			ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE, ir.OANDAND, ir.OOROR, ir.ONOT,
			ir.OADD, ir.OSUB, ir.OMUL, ir.ODIV, ir.OMOD, ir.OLSH, ir.ORSH, ir.OAND,
			ir.OANDNOT, ir.OOR, ir.OXOR, ir.ONEG, ir.OBITNOT:
			return false
		}
		return true
	})
}

func (p *tailPlan) scan(body ir.Nodes) bool {
	for i, s := range body {
		switch n := s.(type) {
		case *ir.IfStmt:
			if len(n.Init()) != 0 || !p.local(n.Cond) || !p.scan(n.Body) || !p.scan(n.Else) {
				return false
			}
		case *ir.AssignStmt:
			if !p.local(n) {
				return false
			}
		case *ir.ReturnStmt:
			v := singleReturn(n)
			if v == nil || i != len(body)-1 {
				return false
			}
			if p.local(v) {
				p.leaves = append(p.leaves, n)
			} else if !p.edge(&body[i], v) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// The only operation we may move from after the recursive call to before
// it is a total integer reduction with the same operator on every path.
func (p *tailPlan) edge(slot *ir.Node, v ir.Node) bool {
	e := tailEdge{slot: slot}
	if b, ok := v.(*ir.BinaryExpr); ok {
		if !b.Type().IsInteger() || p.op != 0 && b.Op() != p.op || !reductionOp(b.Op()) {
			return false
		}
		v, e.term = b.X, b.Y
		if directTarget(b.Y) == p.fn {
			v, e.term = b.Y, b.X
		}
		if !integerTerm(e.term, p.localName) {
			return false
		}
		p.op = b.Op()
	}
	if directTarget(v) != p.fn {
		return false
	}
	call := v.(*ir.CallExpr)
	if call.GoDefer || call.IsDDD || call.Reshape || len(call.Fun.Init()) != 0 || len(call.Init()) != 0 ||
		len(call.KeepAlive) != 0 || len(call.Args) != len(p.params) {
		return false
	}
	for i, arg := range call.Args {
		if !types.Identical(arg.Type(), p.params[i].Type()) || !p.local(arg) {
			return false
		}
	}
	e.call = call
	p.edges = append(p.edges, e)
	return true
}

func (p *tailPlan) lower(body ir.Nodes) {
	pos := p.fn.Pos()
	var acc *ir.Name
	var init ir.Nodes
	if p.op != 0 {
		t := p.fn.Type().Result(0).Type
		acc = typecheck.TempAt(pos, p.fn, t)
		identity := ir.NewZero(pos, t)
		switch p.op {
		case ir.OMUL:
			identity = ir.NewOne(pos, t)
		case ir.OAND:
			identity = ir.NewUnaryExpr(pos, ir.OBITNOT, identity)
		}
		init.Append(typecheck.Stmt(ir.NewAssignStmt(pos, acc, identity)))
		for _, ret := range p.leaves {
			ret.Results[0] = typecheck.Expr(ir.NewBinaryExpr(ret.Pos(), p.op, acc, ret.Results[0]))
		}
	}
	for _, e := range p.edges {
		at := e.call.Pos()
		var next ir.Nodes
		if e.term != nil {
			next.Append(ir.NewAssignOpStmt(at, p.op, acc, e.term))
		}
		// The old headers and counters must all survive evaluation of
		// the last argument, even when two parameters exchange places.
		next.Append(ir.NewAssignListStmt(at, ir.OAS2, append(ir.Nodes(nil), p.params...), e.call.Args))
		next.Append(ir.NewBranchStmt(at, ir.OCONTINUE, nil))
		*e.slot = typecheck.Stmt(ir.NewBlockStmt(at, next))
	}
	p.fn.Body = append(init, typecheck.Stmt(ir.NewForStmt(pos, nil, nil, nil, body, false)))
}
