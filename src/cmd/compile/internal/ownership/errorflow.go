// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Infer the static error convention before changing any signature.
// Each return must supply a literal, nil, or a result with the same
// certificate. Count edges, including distinct returns of the same
// binding. A cycle or an unknown source never proves itself.
func errorFunctions(pkg *ir.Package) map[*ir.Func]bool {
	users := make(map[*ir.Func][]*ir.Func)
	pending := make(map[*ir.Func]int)
	var ready []*ir.Func
	for fn, fact := range pkg.OwnershipSummaries {
		if fact.ErrorResult {
			ready = append(ready, fn)
		}
	}
	for _, fn := range pkg.Funcs {
		if !concreteBody(fn) || fn.Sym().Linkname != "" || fn.Pragma&^ir.Noinline != 0 || !errorSignature(fn.Type()) {
			continue
		}
		out := errorOutput(fn)
		if out != nil && out.Addrtaken() {
			continue
		}
		var sources []*ir.Func
		returns := 0
		invalid := ir.Any(fn, func(v ir.Node) bool {
			// Every subsequent write to a binding must have a
			// proven source, including calls on loop backedges.
			dst, values := errorWrite(v)
			if dst != nil && dst != out && errorDefinition(dst) == nil {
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
			if last == out || staticMessage(last) {
				return false
			}
			call := errorSource(values)
			if !directErrorCall(call) {
				return true
			}
			target := directTarget(call)
			if !errorSignature(target.Type()) {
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
	return changed
}

func directErrorCall(call *ir.CallExpr) bool {
	return call != nil && directTarget(call) != nil && !call.GoDefer && len(call.Init()) == 0 &&
		len(call.KeepAlive) == 0 && !call.IsDDD && call.DeferAt == nil
}

// Only a direct call may be moved into result temporaries. A reference
// to an earlier binding must read its slots without replaying the call.
func forwardedCall(values ir.Nodes) *ir.CallExpr {
	if len(values) == 1 {
		call, _ := values[0].(*ir.CallExpr)
		return call
	}
	return errorTuple(values)
}

// For inference alone, follow a local binding back to its definition.
// The function scan checks later writes separately.
func errorSource(values ir.Nodes) *ir.CallExpr {
	if call := forwardedCall(values); call != nil {
		return call
	}
	x, ok := values[len(values)-1].(*ir.Name)
	if !ok {
		return nil
	}
	return errorDefinition(x)
}

func errorDefinition(x *ir.Name) *ir.CallExpr {
	if x.Class != ir.PAUTO || x.AutoTemp() || x.Addrtaken() || x.IsClosureVar() || x.Type() != types.ErrorType {
		return nil
	}
	dst, call := errorAssignment(x.Defn)
	if dst != x {
		return nil
	}
	return call
}

// Discarding a static message drops no storage. Preserve the original
// call and any simultaneous assignment of its first result.
func discardError(fn *ir.Func, stmt ir.Node, changed map[*ir.Func]bool, locals map[*ir.Name]errorBinding) (ir.Node, *ir.CallExpr) {
	var call *ir.CallExpr
	var as *ir.AssignListStmt
	switch n := stmt.(type) {
	case *ir.CallExpr:
		call = n
	case *ir.AssignStmt:
		if n.Def || !ir.IsBlank(n.X) || len(n.Init()) != 0 {
			return nil, nil
		}
		if x, ok := n.Y.(*ir.Name); ok && locals[x].present != nil {
			n.Y = locals[x].present
			return n, nil
		}
		call, _ = n.Y.(*ir.CallExpr)
	case *ir.AssignListStmt:
		if n.Op() != ir.OAS2 || len(n.Lhs) != 2 || n.Lhs[0].Op() != ir.ONAME || !ir.IsBlank(n.Lhs[1]) {
			return nil, nil
		}
		call = errorTuple(n.Rhs)
		as = n
	}
	if !directErrorCall(call) || !changed[directTarget(call)] {
		return nil, nil
	}
	if as == nil {
		as = ir.NewAssignListStmt(stmt.Pos(), ir.OAS2, nil, nil)
	} else {
		as.Lhs = as.Lhs[:1]
	}
	as.Rhs = checkedErrorValues(fn, call)
	for len(as.Lhs) < len(as.Rhs) {
		as.Lhs.Append(ir.BlankNode)
	}
	as.SetTypecheck(0)
	return typecheck.Stmt(as), call
}
