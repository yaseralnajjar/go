// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/staticinit"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A record carrying an error may need two independent slots for its
// text and identity. Expose field transfers before splitting the record
// so a method sees exactly the same bindings as its caller.
func recordAccessMethod(fn *ir.Func) bool {
	return fn.Type().Recv() != nil && recordParameter(fn) == 0
}

// A transfer operates on one record, passed either as the receiver
// or as an explicit argument. The position comes from the signature
// alone. The body must separately prove every access to the record.
func recordParameter(fn *ir.Func) int {
	t := fn.Type()
	if t.HasShape() || t.IsVariadic() || fn.Wrapper() || fn.ABIWrapper() ||
		fn.Sym().Linkname != "" || fn.Pragma&^ir.Noinline != 0 || ir.IsIntrinsicSym(fn.Sym()) {
		return -1
	}
	index := -1
	for i, p := range t.RecvParams() {
		if scalar(p.Type) || p.Type == types.ErrorType {
			continue
		}
		if index >= 0 || !recordReceiver(p.Type) || t.Recv() != nil && i != 0 {
			return -1
		}
		index = i
	}
	if index < 0 || !scalarResults(t) && !errorSignature(t) {
		return -1
	}
	for _, r := range t.Results() {
		if r.Sym != nil && r.Sym.IsBlank() || !scalar(r.Type) && r.Type != types.ErrorType {
			return -1
		}
	}
	for _, f := range t.RecvParams()[index].Type.Elem().Fields() {
		if f.Type == types.ErrorType {
			return index
		}
	}
	return -1
}

// The front end represents a tuple call with a temporary assignment
// on its first result. Only unpack the exact verified sequence. A final
// call after independent scalar results can also be expanded in place.
func recordAccessCall(fn *ir.Func, stmt ir.Node) *ir.CallExpr {
	var values ir.Nodes
	switch n := stmt.(type) {
	case *ir.CallExpr:
		return n
	case *ir.AssignStmt:
		dst, ok := n.X.(*ir.Name)
		if !ok || len(n.Init()) != 0 && !recordDecl(n, dst) {
			return nil
		}
		values = ir.Nodes{n.Y}
	case *ir.AssignListStmt:
		if !freshBindings(fn, n) {
			return nil
		}
		values = n.Rhs
	case *ir.ReturnStmt:
		if len(n.Init()) != 0 {
			return nil
		}
		values = n.Results
	}
	if len(values) == 0 || values[0] == nil {
		return nil
	}
	if inner := resultCallInit(values[0]); inner != nil {
		if !inner.Def || len(inner.Rhs) != 1 {
			return nil
		}
		call, _ := inner.Rhs[0].(*ir.CallExpr)
		if !directErrorCall(call) || !verifiedResultTemps(fn, call.Fun.Type(), inner, values) {
			return nil
		}
		return call
	}
	for _, v := range values[:len(values)-1] {
		if !scalar(v.Type()) || len(v.Init()) != 0 {
			return nil
		}
		if v.Op() != ir.OLITERAL {
			x, ok := v.(*ir.Name)
			if !ok || x.Curfn != fn || x.Addrtaken() || x.IsClosureVar() || x.Class != ir.PAUTO && x.Class != ir.PPARAM {
				return nil
			}
		}
	}
	call, _ := values[len(values)-1].(*ir.CallExpr)
	if !directErrorCall(call) || call.Fun.Type().NumResults() != 1 {
		return nil
	}
	return call
}

// A field transfer may delegate to other methods on the same receiver.
// Check callees first. A private copy from the unified reader has an
// explicit receiver and must earn exactly the same proof as its source.
func recordTransfers(pkg *ir.Package) recordMethods {
	params := make(map[*ir.Func]int)
	var candidates []*ir.Func
	var size int
	for _, fn := range pkg.Funcs {
		if !concreteDeclaration(fn) {
			continue
		}
		method := pkg.OwnershipMethodOrigins[fn]
		if method == nil {
			method = fn
		}
		if p := recordParameter(method); p >= 0 {
			candidates = append(candidates, fn)
			params[fn] = p
			size += recordCost(fn)
		}
	}
	if len(candidates) == 0 {
		return nil
	}

	// Bound duplication through diamonds, as for channel helpers.
	budget := 8 * size
	methods := make(recordMethods)
	ir.VisitFuncsBottomUp(candidates, func(group []*ir.Func, recursive bool) {
		for _, fn := range group {
			param, ok := params[fn]
			if !ok {
				continue // a callee outside the candidate set
			}
			composed := false
			if !recursive && len(methods) != 0 {
				ir.WithFunc(fn, func() {
					methods.bindErrorOperands(fn)
					composed = methods.compose(fn, param, &budget)
				})
			}
			if !recordAccessBody(fn, param) {
				if composed || pkg.OwnershipMethodOrigins[fn] != nil {
					reject(fn, "invalid record field transfer template")
				}
				continue
			}
			ir.WithFunc(fn, func() {
				if joinRecordReturns(fn) && !recordAccessBody(fn, param) {
					reject(fn, "invalid record field transfer after joining returns")
				}
			})
			methods[fn] = recordTransfer{fn, param, recordCost(fn)}
			markTemplate(pkg, fn)
		}
	})
	return methods
}

type recordTransfer struct {
	target *ir.Func
	param  int // position in RecvParams and the direct call
	cost   int // node count after composition
}
type recordMethods map[*ir.Func]recordTransfer

func recordCost(n ir.Node) int {
	size := 0
	ir.Visit(n, func(ir.Node) { size++ })
	return size
}

func (methods recordMethods) call(fn *ir.Func, stmt ir.Node) (*ir.CallExpr, recordTransfer) {
	call := recordAccessCall(fn, stmt)
	if !directErrorCall(call) || call.RType != nil {
		return nil, recordTransfer{}
	}
	plan, ok := methods[errorTarget(call)]
	if !ok {
		return nil, recordTransfer{}
	}
	params := plan.target.Type().RecvParams()
	if len(call.Args) != len(params) || !types.Identical(call.Args[plan.param].Type(), params[plan.param].Type) {
		return nil, recordTransfer{}
	}
	return call, plan
}

// A call in an if initializer runs once before the test. Keep the
// expanded bindings within the original scope, including on the
// false edge and when composing a method inside another template.
func rewriteRecordCalls(fn *ir.Func, expand func(ir.Node) ir.Nodes) {
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		if branch, ok := stmt.(*ir.IfStmt); ok && len(branch.Init()) == 1 {
			if init := expand(branch.Init()[0]); len(init) > 0 {
				branch.SetInit(nil)
				return ir.Nodes{typecheck.Stmt(ir.NewBlockStmt(branch.Pos(), append(init, branch)))}
			}
		}
		return expand(stmt)
	})
}

// Only substitute direct calls through the original, unchanged receiver.
// The resulting body must still pass recordAccessBody. No callable
// implementation or permission to borrow an arbitrary pointer is added.
func (methods recordMethods) compose(fn *ir.Func, param int, budget *int) bool {
	recv, ok := fn.Type().RecvParams()[param].Nname.(*ir.Name)
	if !ok || recv.Class != ir.PPARAM || recv.Curfn != fn || recv.IsClosureVar() || ir.Reassigned(recv) {
		return false
	}
	composed := false
	rewriteRecordCalls(fn, func(stmt ir.Node) ir.Nodes {
		call, plan := methods.call(fn, stmt)
		if call == nil || call.Args[plan.param] != recv {
			return nil
		}
		if plan.cost > *budget {
			reject(call, "record method graph exceeds the checked expansion budget")
			return nil
		}
		body := plan.expand(fn, stmt, call, recv)
		if len(body) != 0 {
			*budget -= plan.cost
			composed = true
		}
		return body
	})
	return composed
}

func lowerRecordAccesses(pkg *ir.Package) {
	methods := recordTransfers(pkg)
	if len(methods) == 0 {
		return
	}
	for _, fn := range pkg.Funcs {
		if _, ok := methods[fn]; ok || !concreteDeclaration(fn) {
			continue
		}
		ir.WithFunc(fn, func() {
			methods.bindErrorOperands(fn)
			var addressed ir.NameSet
			expand := func(stmt ir.Node) ir.Nodes {
				call, plan := methods.call(fn, stmt)
				if call == nil {
					return nil
				}
				x := localRecordReceiver(fn, call.Args[plan.param], &addressed)
				if x == nil {
					return nil
				}
				return plan.expand(fn, stmt, call, x)
			}
			rewriteRecordCalls(fn, expand)
			checkRecordAddresses(fn, addressed)
		})
	}
}

func localRecordReceiver(fn *ir.Func, arg ir.Node, addressed *ir.NameSet) *ir.Name {
	if addr, ok := arg.(*ir.AddrExpr); ok && addr.Op() == ir.OADDR && len(addr.Init()) == 0 {
		arg = addr.X
	}
	x, ok := arg.(*ir.Name)
	if !ok || x.Curfn != fn || x.Class != ir.PAUTO || x.AutoTemp() || x.IsClosureVar() {
		return nil
	}
	if x.Type().IsPtr() {
		as, ok := x.Defn.(*ir.AssignStmt)
		if !ok || as.X != x || !as.Def || !recordAllocation(fn, as.Y) || ir.Reassigned(x) {
			return nil
		}
	} else {
		addressed.Add(x)
	}
	return x
}

func (plan recordTransfer) expand(fn *ir.Func, stmt ir.Node, call *ir.CallExpr, x *ir.Name) ir.Nodes {
	target, param := plan.target, plan.param
	pos := call.Pos()
	fields := target.Type().RecvParams()[param].Type.Elem().Fields()
	var inputs ir.Nodes
	locals := make(map[*ir.Name]*ir.Name)
	if !bindRecordInputs(fn, target, param, call, locals, &inputs) {
		return nil
	}
	// Each invocation owns its result variables from entry. Keep
	// these distinct from both the receiver and the caller's
	// destinations, even when a result is discarded by the caller.
	for _, f := range target.Type().Results() {
		if f.Sym != nil {
			as := ir.NewAssignStmt(pos, nil, ir.NewZero(pos, f.Type))
			locals[f.Nname.(*ir.Name)] = bindOwnerSlot(fn, as, f.Type)
			inputs.Append(typecheck.Stmt(as))
		}
	}
	var project func(ir.Node) ir.Node
	project = func(n ir.Node) ir.Node {
		switch n.(type) {
		case *ir.BinaryExpr, *ir.UnaryExpr, *ir.LogicalExpr:
			expr := ir.Copy(n)
			ir.EditChildren(expr, project)
			return expr
		}
		if s, ok := n.(*ir.SelectorExpr); ok {
			return typecheck.DotField(pos, x, slices.Index(fields, s.Selection))
		}
		if v, ok := n.(*ir.Name); ok && locals[v] != nil {
			return locals[v]
		}
		return n
	}
	var emit func(ir.Nodes) ir.Nodes
	emit = func(list ir.Nodes) ir.Nodes {
		var body ir.Nodes
		snapshot := func(src ir.Node) *ir.Name {
			as := ir.NewAssignStmt(pos, nil, project(src))
			slot := bindOwnerSlot(fn, as, src.Type())
			body.Append(typecheck.Stmt(as))
			return slot
		}
		for _, op := range list {
			switch n := op.(type) {
			case *ir.BlockStmt:
				body.Append(typecheck.Stmt(ir.NewBlockStmt(pos, emit(n.List))))
			case *ir.IfStmt:
				body.Append(typecheck.Stmt(ir.NewIfStmt(pos, project(n.Cond), emit(n.Body), emit(n.Else))))
			case *ir.AssignOpStmt:
				body.Append(typecheck.Stmt(ir.NewAssignOpStmt(pos, n.AsOp, project(n.X), project(n.Y))))
			case *ir.AssignStmt:
				if n.Def {
					locals[n.X.(*ir.Name)] = snapshot(n.Y)
				} else {
					body.Append(typecheck.Stmt(ir.NewAssignStmt(pos, project(n.X), project(n.Y))))
				}
			case *ir.AssignListStmt:
				// Snapshot the whole right side before changing any
				// field. Commit repeated destinations from left to right.
				values := make([]*ir.Name, len(n.Rhs))
				for i, v := range n.Rhs {
					values[i] = snapshot(v)
				}
				for i, x := range n.Lhs {
					if n.Def {
						locals[x.(*ir.Name)] = values[i]
					} else {
						body.Append(typecheck.Stmt(ir.NewAssignStmt(pos, project(x), values[i])))
					}
				}
			case *ir.ReturnStmt:
				// A discarded call still executes every preceding store.
				// Evaluate its results too, including package sentinels.
				values := recordReturnValues(target, n)
				if len(values) == 0 {
					continue
				}
				replace := func(dst ir.Nodes) {
					for i, v := range values {
						dst[len(dst)-len(values)+i] = project(v)
					}
				}
				switch dst := stmt.(type) {
				case *ir.AssignStmt:
					dst.Y = project(values[0])
					body.Append(dst)
				case *ir.AssignListStmt:
					replace(dst.Rhs)
					body.Append(splitDecls(dst)...)
				case *ir.ReturnStmt:
					replace(dst.Results)
					body.Append(dst)
				case *ir.CallExpr:
					for _, v := range values {
						body.Append(typecheck.Stmt(ir.NewAssignStmt(pos, ir.BlankNode, project(v))))
					}
				}
			}
		}
		return body
	}
	return append(inputs, emit(target.Body)...)
}

// An implicit &x used only by the expanded calls no longer takes the
// address of x. Recheck the remaining body, including hidden operands,
// before making the local eligible for field splitting.
func checkRecordAddresses(fn *ir.Func, candidates ir.NameSet) {
	if len(candidates) == 0 {
		return
	}
	var check func(ir.Node) bool
	check = func(n ir.Node) bool {
		// A capture can retain the address in a different body.
		// An unrelated closure need not disqualify the whole frame.
		if lit, ok := n.(*ir.ClosureExpr); ok {
			for _, v := range lit.Func.ClosureVars {
				delete(candidates, v.Canonical())
			}
		}
		if a, ok := n.(*ir.AddrExpr); ok && a.Op() == ir.OADDR {
			if x, ok := ir.OuterValue(a.X).(*ir.Name); ok {
				delete(candidates, x)
			}
		}
		return len(candidates) == 0 || ir.DoChildrenWithHidden(n, check)
	}
	check(fn)
	for x := range candidates {
		x.SetAddrtaken(false)
	}
}

// Snapshot every input before committing any field write. A tuple
// producer must remain one call, with the original result temporaries.
func bindRecordInputs(fn, target *ir.Func, param int, call *ir.CallExpr, locals map[*ir.Name]*ir.Name, body *ir.Nodes) bool {
	params, args := target.Type().RecvParams(), call.Args
	if len(args) == 1 {
		return true
	}
	for i, arg := range args {
		if !types.Identical(arg.Type(), params[i].Type) {
			return false
		}
	}
	// A tuple producer supplies every explicit argument. Only the
	// implicit receiver can precede it.
	if inner := resultCallInit(args[1]); param == 0 && inner != nil {
		params, args := params[1:], args[1:]
		if !inner.Def || len(inner.Rhs) != 1 {
			return false
		}
		producer, _ := inner.Rhs[0].(*ir.CallExpr)
		if !directErrorCall(producer) || !verifiedResultTemps(fn, producer.Fun.Type(), inner, args) {
			return false
		}
		as := ir.NewAssignListStmt(call.Pos(), ir.OAS2, nil, args)
		as.Def = true
		for _, param := range params {
			slot := declareOwnerSlot(fn, as, param.Type)
			locals[param.Nname.(*ir.Name)] = slot
			as.Lhs.Append(slot)
		}
		body.Append(typecheck.Stmt(as))
		return true
	}
	// Go may evaluate an earlier ordinary read after a later call.
	// Split only when that read cannot observe the distinction.
	effect := false
	for i := len(args) - 1; i >= 0; i-- {
		if i == param {
			continue
		}
		arg := args[i]
		if len(arg.Init()) != 0 {
			return false
		}
		if effect && !stableRecordInput(arg) {
			reject(arg, "cannot snapshot a record argument before later effects, evaluate the arguments into locals first")
			return false
		}
		// The caller has already proved a pointer receiver is a
		// stable fresh allocation. Reading its field cannot fault.
		if field, ok := arg.(*ir.SelectorExpr); ok && field.Op() == ir.ODOTPTR &&
			field.X == call.Args[param] && field.Prealloc == nil {
			continue
		}
		effect = effect || staticinit.AnySideEffects(arg)
	}
	for i, arg := range args {
		if i == param {
			continue
		}
		as := ir.NewAssignStmt(arg.Pos(), nil, arg)
		locals[params[i].Nname.(*ir.Name)] = bindOwnerSlot(fn, as, arg.Type())
		body.Append(typecheck.Stmt(as))
	}
	return true
}

// Non-trapping integer arithmetic on stable inputs does not move any
// reads across a later call. Preserve evaluation order within the tree.
func stableRecordInput(n ir.Node) bool {
	if len(n.Init()) != 0 {
		return false
	}
	if b, ok := n.(*ir.BinaryExpr); ok && b.Type().IsInteger() && b.RType == nil && nonTrappingArithmetic(b.Op()) {
		return stableRecordInput(b.X) && stableRecordInput(b.Y)
	}
	return stableInput(n) || ir.IsNil(n)
}
