// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"go/constant"
	"slices"
)

// The interface plan has verified every caller, including forwarding
// calls. Infer a nonempty buffer only after all inputs are known. An
// unproved input or a cycle cannot supply its own bound.
func (plan *interfacePlan) bufferParams(pkg *ir.Package) map[*ir.Name]bool {
	pending := make(map[*ir.Name]int)
	users := make(map[*ir.Name][]*ir.Name)
	var ready []*ir.Name
	for fn, e := range plan.entries {
		if len(e.calls) == 0 || pkg.OwnershipMethodOrigins[fn] != nil || fn.Type().Recv() != nil {
			continue
		}
		for i, param := range fn.Type().Params() {
			x, ok := param.Nname.(*ir.Name)
			if e.params[i] != nil || !ok || !view(param.Type) || x.Class != ir.PPARAM || x.Curfn != fn || x.IsClosureVar() || ir.Reassigned(x) {
				continue
			}
			missesNil := returnsOnNil(fn, x)
			for _, call := range e.calls {
				arg := call.Args[i]
				if exactSliceLength(arg) > 0 || missesNil && ir.IsNil(arg) {
					continue
				}
				pending[x]++
				if src, ok := arg.(*ir.Name); ok && src.Class == ir.PPARAM {
					users[src] = append(users[src], x)
				}
			}
			if pending[x] == 0 {
				ready = append(ready, x)
			}
		}
	}
	var proved map[*ir.Name]bool
	for len(ready) > 0 {
		x := ready[0]
		ready = ready[1:]
		if proved == nil {
			proved = make(map[*ir.Name]bool)
		}
		proved[x] = true
		for _, dst := range users[x] {
			pending[dst]--
			if pending[dst] == 0 {
				ready = append(ready, dst)
			}
		}
	}
	// Removing one guard can expose another. Visit in declaration
	// order so map iteration cannot affect which programs compile.
	for _, fn := range pkg.Funcs {
		if plan.entries[fn] == nil {
			continue
		}
		for _, field := range fn.Type().Params() {
			if x, ok := field.Nname.(*ir.Name); ok && proved[x] {
				removeEmptyPanic(fn, x)
			}
		}
	}
	return proved
}

// A nil argument can be admitted when the first statement returns
// without using the parameter. Every other read of this unchanged
// header is then on the non-nil path.
func returnsOnNil(fn *ir.Func, x *ir.Name) bool {
	if len(fn.Body) == 0 {
		return false
	}
	first, ok := fn.Body[0].(*ir.IfStmt)
	if !ok || len(first.Init()) != 0 || len(first.Else) != 0 || len(first.Body) == 0 || first.Body[len(first.Body)-1].Op() != ir.ORETURN {
		return false
	}
	for _, stmt := range first.Body[:len(first.Body)-1] {
		if stmt.Op() != ir.OAS {
			return false
		}
	}
	b, ok := first.Cond.(*ir.BinaryExpr)
	return ok && b.Op() == ir.OEQ && len(b.Init()) == 0 && b.X == x && ir.IsNil(b.Y) && len(b.Y.Init()) == 0 &&
		!usesBufferInFallback(first.Body, x)
}

// Discharge only a pure entry check. In particular, do not erase a
// side effect in an initializer or replace the preceding nil return.
func removeEmptyPanic(fn *ir.Func, x *ir.Name) {
	i := 0
	if returnsOnNil(fn, x) {
		i++
	}
	if i >= len(fn.Body) {
		return
	}
	guard, ok := fn.Body[i].(*ir.IfStmt)
	if !ok || len(guard.Init()) != 0 || len(guard.Else) != 0 || len(guard.Body) != 1 {
		return
	}
	b, ok := guard.Cond.(*ir.BinaryExpr)
	if !ok || len(b.Init()) != 0 || !currentLength(b.X, x) {
		return
	}
	if !(b.Op() == ir.OEQ && integerLiteral(b.Y, 0) || b.Op() == ir.OLT && integerLiteral(b.Y, 1)) {
		return
	}
	fail, ok := guard.Body[0].(*ir.UnaryExpr)
	if !ok || fail.Op() != ir.OPANIC || len(fail.Init()) != 0 {
		return
	}
	msg, ok := fail.X.(*ir.ConvExpr)
	if !ok || msg.Op() != ir.OCONVIFACE || len(msg.Init()) != 0 || !ir.IsConst(msg.X, constant.String) || len(msg.X.Init()) != 0 {
		return
	}
	fn.Body = slices.Delete(fn.Body, i, i+1)
	// A reduction may seed its accumulator from the first element.
	// The incoming header is unchanged and all callers were checked.
	ir.VisitList(fn.Body[i:], func(v ir.Node) {
		if at, ok := v.(*ir.IndexExpr); ok && at.Op() == ir.OINDEX && at.X == x && len(at.Init()) == 0 && integerLiteral(at.Index, 0) {
			at.SetBounded(true)
		}
	})
}

// The fallback must not pass a nil buffer along a forwarding edge.
func usesBufferInFallback(body ir.Nodes, x *ir.Name) bool {
	var invalid func(ir.Node) bool
	invalid = func(n ir.Node) bool {
		return n == x || n.Op() == ir.OGOTO || n.Op() == ir.OCLOSURE || ir.DoChildrenWithHidden(n, invalid)
	}
	return slices.ContainsFunc(body, invalid)
}
