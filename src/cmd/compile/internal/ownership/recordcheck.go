// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"maps"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Each path may update several records and return different results.
// After expansion the ordinary flow checks decide which error
// identities and guards reach the caller.
type recordVerifier struct {
	fn             *ir.Func
	roots          ir.NameSet
	buffers        ir.NameSet
	interfaces     ir.NameSet
	locals         ir.NameSet
	specialized    bool
	projectsHeader bool
	loops          int // unlabeled branches target the innermost projected loop
}

func recordAccessBody(fn *ir.Func) bool {
	if !concreteDeclaration(fn) {
		return false
	}
	v := recordVerifier{fn: fn}
	for _, p := range fn.Type().RecvParams() {
		x, ok := p.Nname.(*ir.Name)
		if !ok || x.Class != ir.PPARAM || x.Curfn != fn || x.Addrtaken() || x.IsClosureVar() || x.Type() != p.Type {
			return false
		}
		switch {
		case recordReceiver(p.Type):
			v.roots.Add(x)
		case view(p.Type):
			// The caller retains the backing store. Only buffer reads
			// and synchronous method arguments may use this header.
			v.buffers.Add(x)
		case templateParameter(p.Type):
			// A synchronous call or a projected receiver field can
			// consume this value. Neither can rebind the argument.
			v.interfaces.Add(x)
		case scalar(p.Type) || p.Type == types.ErrorType:
			v.locals.Add(x)
		default:
			return false
		}
	}
	for _, f := range fn.Type().Results() {
		if f.Sym == nil {
			continue
		}
		x, ok := f.Nname.(*ir.Name)
		if !ok || f.Sym.IsBlank() || x.Class != ir.PPARAMOUT || x.Curfn != fn || x.Type() != f.Type ||
			x.Addrtaken() || x.IsClosureVar() {
			return false
		}
		switch {
		case view(f.Type):
			v.buffers.Add(x)
		case scalar(f.Type), f.Type == types.ErrorType:
			v.locals.Add(x)
		default:
			return false
		}
	}
	// An element store or a copy through a borrowed header can use the
	// ordinary method ABI. Keep those calls intact unless the record
	// also needs dispatch projection or the header itself crosses the call.
	body := fn.Body
	if recordIdentityGuard(fn) {
		body = body[1:]
	}
	return v.block(body, true) && (v.projectsHeader || v.specialized && recordTransferInputs(fn, false) || recordQuery(fn) != nil)
}

func (v *recordVerifier) boundField(n ir.Node) bool {
	s, ok := n.(*ir.SelectorExpr)
	if !ok || s.Op() != ir.ODOTPTR || len(s.Init()) != 0 || s.Prealloc != nil ||
		s.Selection == nil || s.Selection.Type != s.Type() || len(s.X.Init()) != 0 {
		return false
	}
	x, ok := s.X.(*ir.Name)
	return ok && v.roots.Has(x) && slices.Contains(x.Type().Elem().Fields(), s.Selection)
}

func (v *recordVerifier) field(s ir.Node) bool {
	if !v.boundField(s) {
		return false
	}
	if s.Type() == types.ErrorType {
		v.specialized = true
		return true
	}
	return scalar(s.Type())
}

// Inputs, named outputs and local definitions all have private
// bindings in the expansion. A bound record field is the only other
// location a transfer may update.
func (v *recordVerifier) destination(n ir.Node) bool {
	if x, ok := n.(*ir.Name); ok {
		return len(x.Init()) == 0 && v.locals.Has(x)
	}
	return v.field(n)
}

func (v *recordVerifier) value(n ir.Node, t *types.Type) bool {
	if n == nil || len(n.Init()) != 0 || !types.Identical(n.Type(), t) || !scalar(t) && t != types.ErrorType {
		return false
	}
	if c, ok := n.(*ir.ConvExpr); ok && integerConversion(c) {
		return v.value(c.X, c.X.Type())
	}
	if x, ok := n.(*ir.Name); ok {
		return v.locals.Has(x) || t == types.ErrorType && x.Class == ir.PEXTERN
	}
	if e, ok := n.(*ir.UnaryExpr); ok {
		return t == types.Types[types.TINT] && (e.Op() == ir.OLEN && v.text(e.X) ||
			(e.Op() == ir.OLEN || e.Op() == ir.OCAP) && v.buffer(e.X))
	}
	if e, ok := n.(*ir.CallExpr); ok {
		if !t.IsInteger() || e.Op() != ir.OMIN && e.Op() != ir.OMAX || !recordBuiltin(e) || e.IsDDD || e.RType != nil {
			return false
		}
		for _, arg := range e.Args {
			if !v.value(arg, t) {
				return false
			}
		}
		return true
	}
	if e, ok := n.(*ir.BinaryExpr); ok {
		safe := nonTrappingArithmetic(e.Op()) || (e.Op() == ir.ODIV || e.Op() == ir.OMOD) && ir.IsConst(e.Y, constant.Int) && !ir.IsZero(e.Y)
		return t.IsInteger() && e.RType == nil && safe && v.value(e.X, t) && v.value(e.Y, t)
	}
	return n.Op() == ir.OLITERAL || ir.IsNil(n) || v.field(n)
}

// Leave calls and buffer loads in their original operands. A short
// circuit may guard both an effect and a failing bound.
func (v *recordVerifier) condition(n ir.Node) bool {
	if len(n.Init()) != 0 || !n.Type().IsBoolean() {
		return false
	}
	switch e := n.(type) {
	case *ir.CallExpr:
		return v.bufferCall(e) && e.Fun.Type().NumResults() == 1
	case *ir.LogicalExpr:
		return v.condition(e.X) && v.condition(e.Y)
	case *ir.UnaryExpr:
		return e.Op() == ir.ONOT && v.condition(e.X)
	case *ir.BinaryExpr:
		switch e.Op() {
		case ir.OEQ, ir.ONE:
			if view(e.X.Type()) && types.Identical(e.X.Type(), e.Y.Type()) {
				return e.RType == nil && (plainNil(e.X) && v.buffer(e.Y) || plainNil(e.Y) && v.buffer(e.X))
			}
			fallthrough
		case ir.OLT, ir.OLE, ir.OGT, ir.OGE:
			return e.RType == nil && types.Identical(e.X.Type(), e.Y.Type()) && v.operand(e.X) && v.operand(e.Y)
		}
		return false
	}
	return v.value(n, n.Type())
}

func (v *recordVerifier) operand(n ir.Node) bool {
	return v.value(n, n.Type()) || v.element(n)
}

func (v *recordVerifier) block(body ir.Nodes, outer bool) bool {
	if !outer && len(body) != 0 {
		// Branch locals cannot establish facts for a sibling.
		parent, buffers := v.locals, v.buffers
		v.locals, v.buffers = maps.Clone(parent), maps.Clone(buffers)
		defer func() { v.locals, v.buffers = parent, buffers }()
	}
	for i, stmt := range body {
		switch n := stmt.(type) {
		case *ir.BlockStmt:
			if len(n.Init()) != 0 || !v.block(n.List, false) {
				return false
			}
		case *ir.IfStmt:
			if len(n.Init()) != 0 || !v.condition(n.Cond) || !v.block(n.Body, false) || !v.block(n.Else, false) {
				return false
			}
		case *ir.BranchStmt:
			if v.loops == 0 || n.Label != nil || len(n.Init()) != 0 || n.Op() != ir.OBREAK && n.Op() != ir.OCONTINUE {
				return false
			}
		case *ir.ForStmt:
			if !v.loop(n) {
				return false
			}
		case *ir.UnaryExpr:
			// A guard can panic before the record is returned. Keep
			// the operation until the concrete count or the caller's
			// unwind path has been checked.
			if !recordPanic(n) {
				return false
			}
		case *ir.BinaryExpr:
			if !v.copyBuffer(n) {
				return false
			}
		case *ir.AssignOpStmt:
			if len(n.Init()) != 0 || !nonTrappingArithmetic(n.AsOp) ||
				!n.X.Type().IsInteger() || !v.destination(n.X) || !v.value(n.Y, n.X.Type()) {
				return false
			}
		case *ir.AssignStmt:
			if !v.assign(n) {
				return false
			}
		case *ir.AssignListStmt:
			if n.Op() != ir.OAS2 || len(n.Lhs) != len(n.Rhs) || n.Def && (len(n.Init()) != len(n.Lhs) || !declaredBindings(v.fn, n, assignmentName)) || !n.Def && len(n.Init()) != 0 {
				return false
			}
			dispatch := v.dispatch(n.Rhs)
			for i, rhs := range n.Rhs {
				if !types.Identical(rhs.Type(), n.Lhs[i].Type()) || !dispatch && !v.value(rhs, n.Lhs[i].Type()) || !n.Def && !v.destination(n.Lhs[i]) {
					return false
				}
			}
			if n.Def {
				for _, x := range n.Lhs {
					v.bindResult(x.(*ir.Name))
				}
			}
		case *ir.CallExpr:
			if !v.dispatchCall(n) {
				return false
			}
		case *ir.ReturnStmt:
			results := recordReturnValues(v.fn, n)
			if i != len(body)-1 || len(n.Init()) != 0 || len(results) != v.fn.Type().NumResults() {
				return false
			}
			dispatch := v.dispatch(results)
			for i, result := range results {
				t := v.fn.Type().Result(i).Type
				// Each exit can return a different header. After projection
				// the caller must prove all of their bounds and lifetimes.
				if types.Identical(result.Type(), t) && t.IsString() && v.textResult(result) {
					v.projectsHeader = true
					continue
				}
				if view(t) && types.Identical(result.Type(), t) && (v.buffer(result) || plainNil(result)) {
					v.projectsHeader = true
					continue
				}
				if !types.Identical(result.Type(), t) || !dispatch && !v.value(result, t) && !v.element(result) && !(t.IsBoolean() && v.condition(result)) {
					return false
				}
			}
			return true
		default:
			return false
		}
	}
	return !outer || v.fn.Type().NumResults() == 0 || recordReturns(body)
}

func (v *recordVerifier) bindResult(x *ir.Name) {
	if view(x.Type()) {
		v.buffers.Add(x)
	} else {
		v.locals.Add(x)
	}
}

func (v *recordVerifier) assign(n *ir.AssignStmt) bool {
	if n.Y == nil {
		x := recordLocal(v.fn, n)
		if x == nil || n.Def || x.Defn != nil || !recordDecl(n, x) {
			return false
		}
		if view(x.Type()) {
			v.buffers.Add(x)
			return true
		}
		if !scalar(x.Type()) && x.Type() != types.ErrorType {
			return false
		}
		v.locals.Add(x)
		return true
	}
	if ir.IsBlank(n.X) {
		if n.Def || len(n.Init()) != 0 || !v.value(n.Y, n.Y.Type()) && !v.copyBuffer(n.Y) {
			return false
		}
		return true
	}
	if !types.Identical(n.X.Type(), n.Y.Type()) {
		return false
	}
	// Joining exits can turn a result into a sequence of assignments.
	// Only a private local may receive both a borrow and a snapshot.
	if x, ok := n.X.(*ir.Name); ok && x.Type().IsString() && v.textResult(n.Y) {
		if n.Def {
			if recordLocal(v.fn, n) != x || x.Defn != n || !recordDecl(n, x) {
				return false
			}
			v.locals.Add(x)
			return true
		}
		return len(n.Init()) == 0 && v.locals.Has(x) && x.Class == ir.PAUTO
	}
	if !n.Def && len(n.Init()) == 0 && templateParameter(n.X.Type()) && v.boundField(n.X) {
		x, ok := n.Y.(*ir.Name)
		if !ok || !v.interfaces.Has(x) || len(x.Init()) != 0 {
			return false
		}
		v.specialized = true
		return true
	}
	if !n.Def && len(n.Init()) == 0 && fixedSlice(n.X.Type()) && v.boundField(n.X) {
		if !plainNil(n.Y) && !v.buffer(n.Y) && !v.acquireBuffer(n.Y) {
			return false
		}
		v.projectsHeader = true
		return true
	}
	if n.Def && (v.buffer(n.Y) || v.acquireBuffer(n.Y)) {
		x := recordLocal(v.fn, n)
		if x == nil || x.Defn != n || !recordDecl(n, x) {
			return false
		}
		v.buffers.Add(x)
		return true
	}
	if x, ok := n.X.(*ir.Name); ok && v.buffers.Has(x) {
		if x.Class == ir.PAUTO || x.Class == ir.PPARAMOUT {
			return !n.Def && len(n.Init()) == 0 && (v.buffer(n.Y) || plainNil(n.Y) || v.acquireBuffer(n.Y))
		}
		// Re-slicing changes the private parameter header only.
		s, ok := n.Y.(*ir.SliceExpr)
		if n.Def || len(n.Init()) != 0 || !ok || s.X != x || !v.buffer(s) {
			return false
		}
		return true
	}
	// Keep element stores as single assignments. The ordinary bounds
	// and loan checks see the actual buffer after field projection.
	if e, ok := n.X.(*ir.IndexExpr); ok {
		if n.Def || len(n.Init()) != 0 || !v.index(e) || !v.buffer(e.X) || !v.value(n.Y, e.Type()) {
			return false
		}
		v.specialized = true
		return true
	}
	if !v.value(n.Y, n.X.Type()) && !(n.Y.Type().IsBoolean() && v.condition(n.Y)) && !v.element(n.Y) && !v.copyBuffer(n.Y) && !v.dispatch(ir.Nodes{n.Y}) {
		return false
	}
	if n.Def {
		x := recordLocal(v.fn, n)
		if x == nil || x.Defn != n || !recordDecl(n, x) {
			return false
		}
		v.bindResult(x)
	} else if len(n.Init()) != 0 || !v.destination(n.X) {
		return false
	}
	return true
}

// A synchronous helper can borrow buffers while producing scalar
// results. The caller checks the actual loans after projection. Keep
// the call intact, even if only one result is used.
func (v *recordVerifier) bufferCall(call *ir.CallExpr) bool {
	if call == nil || call.GoDefer || call.IsDDD || call.DeferAt != nil || call.RType != nil || len(call.Init()) != 0 || len(call.KeepAlive) != 0 {
		return false
	}
	fn := directTarget(call)
	if fn == nil || fn.Type() != call.Fun.Type() || fn.Type().Recv() != nil || fn.Type().IsVariadic() || fn.Type().NumParams() != len(call.Args) || fn.Type().NumResults() == 0 || !scalarResults(fn.Type()) {
		return false
	}
	buffer := false
	for i, arg := range call.Args {
		t := fn.Type().Param(i).Type
		if view(t) && types.Identical(t, arg.Type()) && v.buffer(arg) {
			buffer = true
		} else if !scalar(t) || !v.value(arg, t) {
			return false
		}
	}
	return buffer
}

// A loop has its own declaration scope. Keep its post on the loop so
// a continue executes it but a break does not.
func (v *recordVerifier) loop(n *ir.ForStmt) bool {
	if n.Label != nil || len(n.Init()) > 1 {
		return false
	}
	parent, buffers := v.locals, v.buffers
	v.locals, v.buffers = maps.Clone(parent), maps.Clone(buffers)
	defer func() { v.locals, v.buffers = parent, buffers }()
	if len(n.Init()) != 0 {
		init, ok := n.Init()[0].(*ir.AssignStmt)
		if !ok || !init.Def || !v.assign(init) {
			return false
		}
	}
	if n.Post != nil {
		post, ok := n.Post.(*ir.AssignOpStmt)
		if !ok || !v.block(ir.Nodes{post}, false) {
			return false
		}
	}
	v.loops++
	ok := (n.Cond == nil || v.condition(n.Cond)) && v.block(n.Body, false)
	v.loops--
	return ok
}

func integerConversion(c *ir.ConvExpr) bool {
	return (c.Op() == ir.OCONV || c.Op() == ir.OCONVNOP) && len(c.Init()) == 0 && c.Type().IsInteger() && c.X.Type().IsInteger() &&
		c.TypeWord == nil && c.SrcRType == nil && c.ElemRType == nil && c.ElemElemRType == nil
}

// An element load may fault. Project only a checked source and
// keep the index and conversion at their original evaluation point.
func (v *recordVerifier) element(n ir.Node) bool {
	if c, ok := n.(*ir.ConvExpr); ok {
		if !integerConversion(c) {
			return false
		}
		n = c.X
	}
	e, ok := n.(*ir.IndexExpr)
	if !ok || !v.index(e) || !v.buffer(e.X) && !v.text(e.X) {
		return false
	}
	if v.boundField(e.X) {
		v.projectsHeader = true
	}
	return true
}

func (v *recordVerifier) index(e *ir.IndexExpr) bool {
	return e.Op() == ir.OINDEX && !e.Bounded() && !e.Assigned && e.RType == nil && len(e.Init()) == 0 &&
		scalar(e.Type()) && e.Index.Type().IsInteger() && v.value(e.Index, e.Index.Type())
}

func recordPanic(n *ir.UnaryExpr) bool {
	if n.Op() != ir.OPANIC || len(n.Init()) != 0 {
		return false
	}
	c, ok := n.X.(*ir.ConvExpr)
	if !ok || c.Op() != ir.OCONVIFACE || len(c.Init()) != 0 || len(c.X.Init()) != 0 {
		return false
	}
	x, ok := c.X.(*ir.Name)
	return ir.IsConst(c.X, constant.String) || ok && x.Class == ir.PEXTERN && x.Type() == types.ErrorType
}
