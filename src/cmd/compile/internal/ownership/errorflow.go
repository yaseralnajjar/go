// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Keep the proof on the original literal. Rechecking after a signature
// or a local declaration has changed can lose its source.
type errorPlan struct {
	changed map[*ir.Func]bool
	limited errorModes
	records map[ir.Node]ir.Node // inert record -> verified cause, if any
}

// Infer the checked error convention before changing any signature.
// Each return must supply a literal, nil, an inert record or another
// certified result. Count edges, including distinct returns of the same
// binding. A cycle or an unknown source never proves itself.
func errorFunctions(pkg *ir.Package) errorPlan {
	records := make(map[ir.Node]ir.Node)
	projected := make(errorModes)
	users := make(map[*ir.Func][]*ir.Func)
	pending := make(map[*ir.Func]int)
	var ready []*ir.Func
	for fn, fact := range pkg.OwnershipSummaries {
		if fact.ErrorResult {
			if fact.ErrorMode != ir.ErrorFull {
				projected[fn] = fact.ErrorMode
			}
			ready = append(ready, fn)
		}
	}
	for _, fn := range pkg.Funcs {
		if !concreteDeclaration(fn) && !errorShape(fn) {
			continue
		}
		if fn.Type().Recv() != nil && !supportedMethod(fn) || fn.Sym().Linkname != "" ||
			fn.Pragma&^ir.Noinline != 0 || !errorCallSignature(fn.Type()) {
			continue
		}
		out := errorOutput(fn)
		var origins errorOrigins
		if out != nil && out.Addrtaken() {
			continue
		}
		var sources []*ir.Func
		returns := 0
		invalid := ir.Any(fn, func(v ir.Node) bool {
			// Every subsequent write to a binding must have a
			// proven source, including calls on loop backedges.
			dst, values := errorWrite(v)
			if root := origins.source(dst); root != nil && root != out && errorDefinition(root) == nil && !staticErrorLocal(root) {
				return false
			}
			if ret, ok := v.(*ir.ReturnStmt); ok {
				returns++
				if len(ret.Init()) != 0 {
					return true
				}
				values = ret.Results
				if len(values) == 0 {
					return out == nil
				}
				if len(values) != fn.Type().NumResults() {
					return true
				}
			}
			if len(values) == 0 {
				return false
			}
			last := values[len(values)-1]
			x, _ := last.(*ir.Name)
			x = origins.source(x)
			if lit := errorRecord(fn, last); v.Op() == ir.ORETURN && lit != nil {
				mode := ir.ErrorPresence
				cause, ok := recordCause(lit)
				records[last] = cause
				if ok {
					mode = ir.ErrorMatch
				}
				projected[fn] = max(projected[fn], mode)
				return false
			}
			if last == out || staticMessage(last) || staticErrorLocal(x) {
				return false
			}
			call := forwardedCall(values)
			if call == nil {
				call = errorDefinition(x)
			}
			if !directErrorCall(call) {
				return true
			}
			target := errorTarget(call)
			if !errorCallSignature(target.Type()) {
				return true
			}
			sources = append(sources, target)
			return false
		})
		if invalid || returns == 0 {
			continue
		}
		if len(sources) == 0 {
			ready = append(ready, fn)
		} else {
			pending[fn] = len(sources)
			for _, source := range sources {
				users[source] = append(users[source], fn)
			}
		}
	}
	changed := make(map[*ir.Func]bool)
	for len(ready) > 0 {
		fn := ready[0]
		ready = ready[1:]
		if changed[fn] {
			continue
		}
		changed[fn] = true
		for _, user := range users[fn] {
			pending[user]--
			if pending[user] == 0 {
				ready = append(ready, user)
			}
		}
	}
	plan := errorPlan{changed: changed, limited: projected, records: records}
	plan.inferErrorModes(pkg)
	return plan
}

// The receiver is argument zero of a direct method expression. Leave
// implicit wrappers and promoted methods to the ordinary rejection path.
func errorTarget(call *ir.CallExpr) *ir.Func {
	if call.Op() != ir.OCALLFUNC {
		return nil
	}
	sel, ok := call.Fun.(*ir.SelectorExpr)
	if !ok {
		return directTarget(call)
	}
	if sel.Op() != ir.OMETHEXPR || sel.Selection == nil || len(sel.Init()) != 0 {
		return nil
	}
	name := ir.MethodExprName(sel)
	if name == nil || name.Func == nil || !supportedMethod(name.Func) && !recordAccessMethod(name.Func) && !protocolMethod(name.Func) ||
		!types.Identical(sel.X.Type(), name.Func.Type().Recv().Type) || len(call.Args) != 1+name.Func.Type().NumParams() {
		return nil
	}
	return name.Func
}

func directErrorCall(call *ir.CallExpr) bool {
	return call != nil && errorTarget(call) != nil && !call.GoDefer && len(call.Init()) == 0 &&
		len(call.KeepAlive) == 0 && !call.IsDDD && call.DeferAt == nil
}

// Only a direct call may be moved into result temporaries. A reference
// to an earlier binding must read its slots without replaying the call.
func forwardedCall(values ir.Nodes) *ir.CallExpr {
	if len(values) == 1 {
		call, _ := values[0].(*ir.CallExpr)
		return call
	}
	return trailingErrorCall(values)
}

// A declaration copies the current error value, including its identity.
// Follow definitions only to decide whether both slots can use the
// checked representation. Each subsequent write is checked independently.
// Never redirect a use to the source, which may have been overwritten.
type errorOrigins map[*ir.Name]*ir.Name

func (m *errorOrigins) source(x *ir.Name) *ir.Name {
	var path []*ir.Name
	for errorLocal(x) {
		if root, ok := (*m)[x]; ok {
			x = root
			break
		}
		as, ok := x.Defn.(*ir.AssignStmt)
		if !ok || !as.Def || as.X != x || !recordDecl(as, x) {
			break
		}
		y, ok := as.Y.(*ir.Name)
		if !ok || !errorLocal(y) || y.Curfn != x.Curfn {
			break
		}
		if *m == nil {
			*m = make(errorOrigins)
		}
		(*m)[x] = nil // a cycle has no certified source
		path = append(path, x)
		x = y
	}
	for _, v := range path {
		(*m)[v] = x
	}
	return x
}

func errorLocal(x *ir.Name) bool {
	return x != nil && x.Class == ir.PAUTO && !x.AutoTemp() && !x.Addrtaken() && !x.IsClosureVar() && x.Type() == types.ErrorType
}

// A local initially holding nil or a sentinel needs no call edge.
// Its other writes still participate in inference and the final audit.
func staticErrorLocal(x *ir.Name) bool {
	if !errorLocal(x) {
		return false
	}
	as, ok := x.Defn.(*ir.AssignStmt)
	if !ok || !as.Def || as.X != x || as.Y == nil {
		return false
	}
	_, sentinel := sentinelName(as.Y)
	_, tag := constantError(as.Y)
	return sentinel || tag != "" || ir.IsNil(as.Y) && len(as.Y.Init()) == 0
}

// Normalize independent error declarations before computing their
// origins. No initializer may call user code or refer to a new name.
// Keep simultaneous assignments to existing names intact.
func splitErrorDecls(fn *ir.Func, stmt ir.Node) ir.Nodes {
	as, ok := stmt.(*ir.AssignListStmt)
	if !ok || !freshDecls(fn, as) {
		return nil
	}
	scope := initializerScope{fn: fn, decl: as}
	hasError := false
	for i, v := range as.Rhs {
		if scalar(v.Type()) && types.Identical(v.Type(), as.Lhs[i].Type()) && scope.value(v) {
			continue
		}
		if as.Lhs[i].Type() != types.ErrorType || v.Type() != types.ErrorType || len(v.Init()) != 0 {
			return nil
		}
		hasError = true
		if !staticMessage(v) {
			x, _ := v.(*ir.Name)
			if !errorLocal(x) || x.Curfn != fn || x.Defn == as {
				return nil
			}
		}
	}
	if !hasError {
		return nil
	}
	return splitDecls(as)
}

// For var err error the reader emits a declaration and an implicit zero
// without setting Defn. Give just that shape the explicit nil initializer
// so loop iterations, shadowing and subsequent writes use the same rules
// as var err error = nil.
func explicitErrorZeros(fn *ir.Func) {
	ir.Visit(fn, func(n ir.Node) {
		as, ok := n.(*ir.AssignStmt)
		if !ok || as.Y != nil || as.Def || len(as.Init()) != 1 {
			return
		}
		x, _ := as.X.(*ir.Name)
		if !errorLocal(x) || x.Curfn != fn || x.Defn != nil {
			return
		}
		d, ok := as.Init()[0].(*ir.Decl)
		if !ok || d.Op() != ir.ODCL || d.X != x || len(d.Init()) != 0 {
			return
		}
		as.Def, x.Defn = true, as
		as.Y = ir.NewZero(as.Pos(), x.Type())
	})
}

func errorDefinition(x *ir.Name) *ir.CallExpr {
	if !errorLocal(x) {
		return nil
	}
	dst, call := errorAssignment(x.Defn)
	if dst != x {
		return nil
	}
	return call
}

// Discarding a static message drops no storage. Preserve the original
// call and any simultaneous assignment of the leading results.
func discardError(fn *ir.Func, stmt ir.Node, changed map[*ir.Func]bool, locals map[*ir.Name]errorBinding) (ir.Node, *ir.CallExpr) {
	var call *ir.CallExpr
	var as *ir.AssignListStmt
	switch n := stmt.(type) {
	case *ir.GoDeferStmt:
		// Leave the call at its registration site. The defer pass
		// snapshots operands now and discards pointer-free results
		// and static error strings only when it replays the call.
		call, _ = n.Call.(*ir.CallExpr)
		if n.Op() != ir.ODEFER || n.DeferAt != nil || call == nil || len(call.Init()) != 0 ||
			call.IsDDD || call.DeferAt != nil || len(call.KeepAlive) != 0 {
			return nil, nil
		}
		target := directTarget(call)
		if target == nil || call.Fun != target.Nname || !changed[target] || !frameErrorResults(target) {
			return nil, nil
		}
		call.SetType(target.Type().ResultsTuple())
		return n, call
	case *ir.CallExpr:
		call = n
	case *ir.AssignStmt:
		if n.Def || !ir.IsBlank(n.X) || len(n.Init()) != 0 {
			return nil, nil
		}
		if x, ok := n.Y.(*ir.Name); ok && locals[x].tag != nil {
			n.Y = locals[x].tag
			return n, nil
		}
		call, _ = n.Y.(*ir.CallExpr)
	case *ir.AssignListStmt:
		if !errorDestinations(n) || !ir.IsBlank(n.Lhs[len(n.Lhs)-1]) {
			return nil, nil
		}
		call = trailingErrorCall(n.Rhs)
		as = n
	}
	if !directErrorCall(call) || !changed[errorTarget(call)] {
		return nil, nil
	}
	if as == nil {
		as = ir.NewAssignListStmt(stmt.Pos(), ir.OAS2, nil, nil)
	} else {
		as.Lhs = as.Lhs[:len(as.Lhs)-1]
	}
	as.Rhs = checkedErrorValues(fn, call)
	for len(as.Lhs) < len(as.Rhs) {
		as.Lhs.Append(ir.BlankNode)
	}
	as.SetTypecheck(0)
	return typecheck.Stmt(as), call
}

// A direct shape has a body in every package emitting it. Infer the
// same static error convention in each copy. A dictionary supplies
// neither the error payload nor the identity of a checked callee.
func errorShape(fn *ir.Func) bool {
	return shapeBody(fn) && !fn.Nname.Addrtaken() && errorCallSignature(fn.Type())
}
