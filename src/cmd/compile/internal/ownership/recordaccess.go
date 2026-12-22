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
	t := fn.Type()
	if t.Recv() == nil || !recordReceiver(t.Recv().Type) || t.HasShape() || t.IsVariadic() || fn.Wrapper() || fn.ABIWrapper() ||
		fn.Sym().Linkname != "" || fn.Pragma&^ir.Noinline != 0 || ir.IsIntrinsicSym(fn.Sym()) {
		return false
	}
	for _, p := range t.Params() {
		if !scalar(p.Type) && p.Type != types.ErrorType {
			return false
		}
	}
	if !scalarResults(t) && !errorSignature(t) {
		return false
	}
	for _, r := range t.Results() {
		if r.Sym != nil || !scalar(r.Type) && r.Type != types.ErrorType {
			return false
		}
	}
	return slices.ContainsFunc(t.Recv().Type.Elem().Fields(), func(f *types.Field) bool { return f.Type == types.ErrorType })
}

// Check both the declaration and the private copy with an explicit
// receiver. Model only straight-line transfers between scalar and
// error fields. Package errors still need the ordinary sentinel proof.
// A local declaration takes a snapshot before subsequent field writes.
func recordAccessBody(fn *ir.Func) bool {
	if !concreteDeclaration(fn) || len(fn.Type().RecvParams()) == 0 {
		return false
	}
	recv := fn.Type().RecvParams()[0]
	if recv.Nname == nil || !recordReceiver(recv.Type) {
		return false
	}
	fields := recv.Type.Elem().Fields()
	used := false
	field := func(n ir.Node) bool {
		s, ok := n.(*ir.SelectorExpr)
		if !ok || s.Op() != ir.ODOTPTR || s.X != recv.Nname || len(s.Init()) != 0 || s.Prealloc != nil ||
			s.Selection == nil || s.Selection.Type != s.Type() || !slices.Contains(fields, s.Selection) {
			return false
		}
		if s.Type() == types.ErrorType {
			used = true
			return true
		}
		return scalar(s.Type())
	}
	var locals ir.NameSet
	for _, p := range fn.Type().RecvParams()[1:] {
		x, ok := p.Nname.(*ir.Name)
		if !ok || x.Class != ir.PPARAM || x.Curfn != fn || x.Addrtaken() || x.IsClosureVar() ||
			x.Type() != p.Type || !scalar(p.Type) && p.Type != types.ErrorType {
			return false
		}
		locals.Add(x)
	}
	value := func(n ir.Node, t *types.Type) bool {
		if n == nil || len(n.Init()) != 0 || !types.Identical(n.Type(), t) || !scalar(t) && t != types.ErrorType {
			return false
		}
		if x, ok := n.(*ir.Name); ok {
			return locals.Has(x) || t == types.ErrorType && x.Class == ir.PEXTERN
		}
		return n.Op() == ir.OLITERAL || ir.IsNil(n) || field(n)
	}
	for i, stmt := range fn.Body {
		switch n := stmt.(type) {
		case *ir.AssignOpStmt:
			if len(n.Init()) != 0 || !nonTrappingArithmetic(n.AsOp) ||
				!n.X.Type().IsInteger() || !field(n.X) || !value(n.Y, n.X.Type()) {
				return false
			}
		case *ir.AssignStmt:
			if !value(n.Y, n.X.Type()) {
				return false
			}
			if n.Def {
				x := recordLocal(fn, n)
				if x == nil || x.Defn != n || !recordDecl(n, x) {
					return false
				}
				locals.Add(x)
			} else if len(n.Init()) != 0 || !field(n.X) {
				return false
			}
		case *ir.AssignListStmt:
			if n.Op() != ir.OAS2 || len(n.Lhs) != len(n.Rhs) || n.Def && !freshDecls(fn, n) || !n.Def && len(n.Init()) != 0 {
				return false
			}
			for i, v := range n.Rhs {
				if !value(v, n.Lhs[i].Type()) || !n.Def && !field(n.Lhs[i]) {
					return false
				}
			}
			if n.Def {
				for _, x := range n.Lhs {
					locals.Add(x.(*ir.Name))
				}
			}
		case *ir.ReturnStmt:
			if i != len(fn.Body)-1 || len(n.Init()) != 0 || len(n.Results) != fn.Type().NumResults() {
				return false
			}
			for i, v := range n.Results {
				if !value(v, fn.Type().Result(i).Type) {
					return false
				}
			}
			return used
		default:
			return false
		}
	}
	return used && fn.Type().NumResults() == 0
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
	origins := make(map[*ir.Func]*ir.Func)
	var candidates []*ir.Func
	var size int
	for _, fn := range pkg.Funcs {
		method := pkg.OwnershipMethodOrigins[fn]
		if method == nil {
			method = fn
		}
		if concreteDeclaration(fn) && recordAccessMethod(method) {
			candidates = append(candidates, fn)
			origins[fn] = method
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
			original := origins[fn]
			if original == nil {
				continue // a callee outside the candidate set
			}
			composed := false
			if !recursive && len(methods) != 0 {
				ir.WithFunc(fn, func() {
					composed = methods.compose(fn, &budget)
				})
			}
			if !recordAccessBody(fn) {
				if composed || fn != original {
					reject(fn, "invalid record field transfer template")
				}
				continue
			}
			methods[fn] = recordCost(fn)
			markTemplate(pkg, fn)
		}
	})
	return methods
}

type recordMethods map[*ir.Func]int // node count after composition

func recordCost(fn *ir.Func) int {
	size := 0
	ir.Visit(fn, func(ir.Node) { size++ })
	return size
}

func (methods recordMethods) call(fn *ir.Func, stmt ir.Node) (*ir.CallExpr, *ir.Func) {
	call := recordAccessCall(fn, stmt)
	if call == nil || !directErrorCall(call) || call.RType != nil {
		return nil, nil
	}
	target := errorTarget(call)
	if methods[target] == 0 || len(call.Args) != len(target.Type().RecvParams()) ||
		!types.Identical(call.Args[0].Type(), target.Type().RecvParams()[0].Type) {
		return nil, nil
	}
	return call, target
}

// Only substitute direct calls through the original, unchanged receiver.
// The resulting body must still pass recordAccessBody. No callable
// implementation or permission to borrow an arbitrary pointer is added.
func (methods recordMethods) compose(fn *ir.Func, budget *int) bool {
	recv, ok := fn.Type().RecvParams()[0].Nname.(*ir.Name)
	if !ok || recv.Class != ir.PPARAM || recv.Curfn != fn || recv.IsClosureVar() || ir.Reassigned(recv) {
		return false
	}
	composed := false
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		call, target := methods.call(fn, stmt)
		if call == nil || call.Args[0] != recv {
			return nil
		}
		if methods[target] > *budget {
			reject(call, "record method graph exceeds the checked expansion budget")
			return nil
		}
		body := expandRecordAccess(fn, target, stmt, call, recv)
		if len(body) != 0 {
			*budget -= methods[target]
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
		if methods[fn] != 0 || !concreteDeclaration(fn) {
			continue
		}
		ir.WithFunc(fn, func() {
			var addressed ir.NameSet
			expand := func(stmt ir.Node) ir.Nodes {
				call, target := methods.call(fn, stmt)
				if call == nil {
					return nil
				}
				x := localRecordReceiver(fn, call.Args[0], &addressed)
				if x == nil {
					return nil
				}
				return expandRecordAccess(fn, target, stmt, call, x)
			}
			rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
				if branch, ok := stmt.(*ir.IfStmt); ok && len(branch.Init()) == 1 {
					if init := expand(branch.Init()[0]); len(init) > 0 {
						branch.SetInit(nil)
						return ir.Nodes{typecheck.Stmt(ir.NewBlockStmt(branch.Pos(), append(init, branch)))}
					}
				}
				return expand(stmt)
			})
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

func expandRecordAccess(fn, target *ir.Func, stmt ir.Node, call *ir.CallExpr, x *ir.Name) ir.Nodes {
	pos := call.Pos()
	fields := target.Type().RecvParams()[0].Type.Elem().Fields()
	var body ir.Nodes
	locals := make(map[*ir.Name]*ir.Name)
	if !bindRecordInputs(fn, target, call, locals, &body) {
		return nil
	}
	project := func(n ir.Node) ir.Node {
		if s, ok := n.(*ir.SelectorExpr); ok {
			return typecheck.DotField(pos, x, slices.Index(fields, s.Selection))
		}
		if v, ok := n.(*ir.Name); ok && locals[v] != nil {
			return locals[v]
		}
		return n
	}
	snapshot := func(src ir.Node) *ir.Name {
		as := ir.NewAssignStmt(pos, nil, project(src))
		slot := bindOwnerSlot(fn, as, src.Type())
		body.Append(typecheck.Stmt(as))
		return slot
	}
	for _, op := range target.Body {
		switch n := op.(type) {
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
			if len(n.Results) == 0 {
				continue
			}
			replace := func(values ir.Nodes) {
				for i, v := range n.Results {
					values[len(values)-len(n.Results)+i] = project(v)
				}
			}
			switch dst := stmt.(type) {
			case *ir.AssignStmt:
				dst.Y = project(n.Results[0])
				body.Append(dst)
			case *ir.AssignListStmt:
				replace(dst.Rhs)
				body.Append(splitDecls(dst)...)
			case *ir.ReturnStmt:
				replace(dst.Results)
				body.Append(dst)
			case *ir.CallExpr:
				for _, v := range n.Results {
					body.Append(typecheck.Stmt(ir.NewAssignStmt(pos, ir.BlankNode, project(v))))
				}
			}
		}
	}
	return body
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
func bindRecordInputs(fn, target *ir.Func, call *ir.CallExpr, locals map[*ir.Name]*ir.Name, body *ir.Nodes) bool {
	params, args := target.Type().RecvParams()[1:], call.Args[1:]
	if len(args) == 0 {
		return true
	}
	for i, arg := range args {
		if !types.Identical(arg.Type(), params[i].Type) {
			return false
		}
	}
	if inner := resultCallInit(args[0]); inner != nil {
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
			field.X == call.Args[0] && field.Prealloc == nil {
			continue
		}
		effect = effect || staticinit.AnySideEffects(arg)
	}
	for i, arg := range args {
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
