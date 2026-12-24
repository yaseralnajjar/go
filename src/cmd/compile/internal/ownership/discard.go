// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// A statement owns discarded results and immediate argument
// temporaries through the end of their last consuming expression.
// Give them a private scope so normal binding, unwind and drop checks
// apply on every exit.
func lowerTemporaryOwners(fn *ir.Func, receives sliceReceives, deadlines selectDeadlines) []*ir.CallExpr {
	temps := temporaryOwners{fn: fn, deadlines: deadlines}
	scheduler := frameScheduler(fn)
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		if scheduler {
			if body := receives.statement(fn, stmt); body != nil {
				return body
			}
		}
		return temps.statement(stmt)
	})
	return temps.factories
}

type temporaryOwners struct {
	fn        *ir.Func
	factories []*ir.CallExpr
	deadlines selectDeadlines
}

func (t *temporaryOwners) bind(v ir.Node) *ir.AssignStmt {
	if call, ok := v.(*ir.CallExpr); ok && call.Type().IsPtr() {
		t.factories = append(t.factories, call)
	}
	as := ir.NewAssignStmt(v.Pos(), ir.BlankNode, v)
	bindOwnerSlot(t.fn, as, v.Type())
	return typecheck.Stmt(as).(*ir.AssignStmt)
}

// Return a replacement only if this statement needs a temporary scope.
// Declarations, control flow and the final assignment stay outside it.
func (t *temporaryOwners) statement(stmt ir.Node) ir.Nodes {
	block := func(body ir.Nodes) ir.Node {
		return typecheck.Stmt(ir.NewBlockStmt(stmt.Pos(), body))
	}
	switch n := stmt.(type) {
	case *ir.CallExpr:
		if n.Type() != nil && n.Type().IsFuncArgStruct() && (ownedSliceCall(n) || ownedTextTuple(directTarget(n))) {
			values := callValues(t.fn, n)
			dst := make(ir.Nodes, len(values))
			for i := range dst {
				dst[i] = ir.BlankNode
			}
			as := ir.NewAssignListStmt(n.Pos(), ir.OAS2, dst, values)
			bindDiscardedResults(t.fn, as)
			return ir.Nodes{typecheck.Stmt(as)}
		}
	case *ir.AssignListStmt:
		if n.Op() == ir.OAS2 && len(n.Lhs) > 1 && len(n.Lhs) == len(n.Rhs) {
			inner := resultCallInit(n.Rhs[0])
			if inner != nil && len(inner.Rhs) == 1 {
				if call, ok := inner.Rhs[0].(*ir.CallExpr); ok && (ownedSliceCall(call) || ownedTextTuple(directTarget(call))) {
					bindDiscardedResults(t.fn, n)
				}
			}
		}
	case *ir.SendStmt:
		if freshSend(t.fn, n) {
			// A private queue and its sends share a lexical scope.
			return append(t.saveSend(n), n)
		}
	case *ir.SelectStmt:
		if body := t.selectSends(n); body != nil {
			return ir.Nodes{block(append(body, n))}
		}
	}
	if as, ok := stmt.(*ir.AssignStmt); ok {
		if inputs := listInputs(t.fn, as); inputs != nil {
			return inputs
		}
	}
	if values := scalarOperands(stmt); len(values) != 0 {
		var plan operandPlan
		for i := range values {
			if !plan.scalar(&values[i]) {
				break
			}
		}
		if body := t.emit(plan.prefix()); len(body) > 0 {
			return ir.Nodes{block(body), stmt}
		}
		return nil
	}
	discard := stmt
	if as, ok := stmt.(*ir.AssignStmt); ok && !as.Def && ir.IsBlank(as.X) && len(as.Init()) == 0 {
		discard = as.Y
	}
	if owner := temporaryOwner(discard); owner != nil {
		return ir.Nodes{block(ir.Nodes{t.bind(owner)})}
	}
	operand := testOperand(stmt)
	expr := entryExpression(stmt, operand)
	if expr == nil {
		return nil
	}
	if root := logicalOperand(operand); root != nil && ir.Any(*root, func(v ir.Node) bool { return temporaryOwner(v) != nil }) {
		return ir.Nodes{block(splitLogical(t.fn, root)), stmt}
	}
	body := t.emit(temporaryInputs(expr))
	if len(body) == 0 {
		return nil
	}
	if operand == nil {
		return ir.Nodes{block(append(body, stmt))}
	}
	return ir.Nodes{block(append(body, t.save(operand))), stmt}
}

// A blank owner lasts through its defining statement. Scalar blanks
// need no temporary and named destinations keep their original identity.
func bindDiscardedResults(fn *ir.Func, as *ir.AssignListStmt) {
	text := ownedTextIndex(directTarget(resultInvocation(as.Rhs)))
	for i, v := range as.Rhs {
		if (v.Type().IsSlice() || i == text) && ir.IsBlank(as.Lhs[i]) {
			as.Def = true
			as.Lhs[i] = declareOwnerSlot(fn, as, v.Type())
		}
	}
}

// Only scalar values leave a temporary scope.
func (t *temporaryOwners) save(slot *ir.Node) ir.Node {
	v := *slot
	tmp := typecheck.TempAt(v.Pos(), t.fn, v.Type())
	*slot = tmp
	return typecheck.Stmt(ir.NewAssignStmt(v.Pos(), tmp, v))
}

// A step either binds a fresh owner for the enclosing expression or
// saves a scalar value. Nested owners of a scalar die as soon as it has
// been computed. In particular, one argument can finish and release its
// storage before the next argument starts.
type operandStep struct {
	slot   *ir.Node
	owner  ir.Node
	inputs []operandStep
}

func (t *temporaryOwners) emit(steps []operandStep) ir.Nodes {
	var body ir.Nodes
	for _, step := range steps {
		if step.owner != nil {
			as := t.bind(step.owner)
			*step.slot = as.X
			body = append(body, as)
			continue
		}
		inner := t.emit(step.inputs)
		save := t.save(step.slot)
		if len(inner) > 0 {
			save = typecheck.Stmt(ir.NewBlockStmt(save.Pos(), append(inner, save)))
		}
		body = append(body, save)
	}
	return body
}

// A definition may have a single, side-effect-free declaration.
func entryExpression(stmt ir.Node, operand *ir.Node) ir.Node {
	if as, ok := stmt.(*ir.AssignStmt); ok && as.Def {
		x, ok := as.X.(*ir.Name)
		if !ok || x.Defn != as || x.Class != ir.PAUTO || !recordDecl(as, x) {
			return nil
		}
	} else if len(stmt.Init()) != 0 {
		return nil
	}
	v := stmt
	if operand != nil {
		v = *operand
		if v == nil || len(v.Init()) != 0 || v.Type() == nil || !scalar(v.Type()) {
			return nil
		}
	}
	return v
}

// Evaluate scalar operands before printing, returning or committing
// any destination. Leave single returns to testOperand and assignments
// with indexed or indirect destinations to the general store checks.
func scalarOperands(stmt ir.Node) ir.Nodes {
	var values ir.Nodes
	switch n := stmt.(type) {
	case *ir.AssignListStmt:
		if n.Op() != ir.OAS2 || len(n.Lhs) != len(n.Rhs) {
			return nil
		}
		for _, dst := range n.Lhs {
			if dst.Op() != ir.ONAME || !ir.IsBlank(dst) && !scalar(dst.Type()) {
				return nil
			}
		}
		for _, init := range n.Init() {
			d, ok := init.(*ir.Decl)
			if !ok || d.Op() != ir.ODCL || d.X.Defn != n || len(d.Init()) != 0 {
				return nil
			}
		}
		values = n.Rhs
	case *ir.ReturnStmt:
		if len(n.Init()) != 0 || len(n.Results) < 2 {
			return nil
		}
		values = n.Results
	case *ir.CallExpr:
		if n.Op() != ir.OPRINT && n.Op() != ir.OPRINTLN || !eagerCall(n) {
			return nil
		}
		values = n.Args
	}
	for _, v := range values {
		if v.Type() == nil || !scalar(v.Type()) {
			return nil
		}
	}
	return values
}

// Leave returned formals and borrowed views with their original owners.
// A pointer result with a provisional local fact is audited once all
// functions have final summaries.
func temporaryOwner(n ir.Node) ir.Node {
	// Unlike byte views, a rune conversion always needs independent
	// encoded storage, even for an immediate comparison or call.
	if v, ok := n.(*ir.ConvExpr); ok && v.Op() == ir.ORUNES2STR && len(v.Init()) == 0 && ir.StringSnapshotSource(v) {
		return v
	}
	if m, ok := n.(*ir.MakeExpr); ok {
		if _, ok := constantMake(m); ok {
			return m
		}
		return nil
	}
	call, ok := n.(*ir.CallExpr)
	if !ok || call.Op() != ir.OCALLFUNC || call.GoDefer || len(call.Init()) != 0 || call.Type() == nil {
		return nil
	}
	switch t := call.Type(); {
	case t.IsPtr():
		if freshPointerCall(call, true) {
			return call
		}
	case t.IsString():
		if ownsString(directTarget(call)) {
			return call
		}
	case t.IsSlice():
		if _, ok := fixedCallee(call); ok || cloneCallee(call) || ownedSliceCall(call) || returnsList(directTarget(call)) {
			return call
		}
	}
	return nil
}
