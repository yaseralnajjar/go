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

// A projection returns an existing link, possibly through other links.
// The referent has no fixed offset from the argument. Keep the typed
// path until the caller can resolve the actual objects and their loans.
// A private builder owns its backing store. Its view operation has
// a distinct lifetime contract and must keep its own method summary.
// This signature only requests a body. It never certifies a borrow.
func linkSignature(fn *ir.Func) bool {
	t := fn.Type()
	args := t.RecvParams()
	return len(args) == 1 && !t.HasShape() && !t.IsVariadic() &&
		args[0].Type.IsPtr() && args[0].Type.Elem().IsStruct() && !builderType(args[0].Type.Elem()) &&
		t.NumResults() == 1 && linkResult(t.Result(0).Type)
}

// Keep the dictionary out of the data path. Check only the signature
// here so diagnostics can still identify a projection after its
// template body has been removed.
func linkShape(t *types.Type) bool {
	return shapeFunction(t) && !t.IsVariadic() && t.NumParams() == 2 &&
		t.Param(1).Type.IsPtr() && recordType(t.Param(1).Type.Elem()) &&
		t.NumResults() == 1 && linkResult(t.Result(0).Type)
}

func linkResult(t *types.Type) bool { return t.IsPtr() || view(t) }

type linkPaths map[*ir.Func][]recordKey

func linkParam(fn *ir.Func) *ir.Name {
	if len(fn.Body) == 0 || fn.Sym().Linkname != "" || fn.Pragma&^ir.Noinline != 0 || ir.IsIntrinsicSym(fn.Sym()) {
		return nil
	}
	sig := fn.Type()
	if shapeBody(fn) {
		if !linkShape(sig) {
			return nil
		}
	} else if !concreteDeclaration(fn) || !linkSignature(fn) {
		return nil
	}
	arg := sig.RecvParams()[firstDataParam(fn)]
	if !arg.Type.IsPtr() || !recordType(arg.Type.Elem()) {
		return nil
	}
	x, ok := arg.Nname.(*ir.Name)
	if !ok || x.Curfn != fn || x.Class != ir.PPARAM || x.IsClosureVar() || x.Addrtaken() {
		return nil
	}
	return x
}

// Follow the return expression back to the exact parameter. Read each
// callee's path in the caller's types, without editing either body. A
// caller can select fields on both sides of a call, so a summary must
// retain every intermediate link, not just the final pointee.
func (paths linkPaths) resolve(fn *ir.Func, x *ir.Name, budget *int) []recordKey {
	i := len(fn.Body) - 1
	n := singleReturn(fn.Body[i])
	if n == nil || !types.IdenticalStrict(n.Type(), fn.Type().Result(0).Type) {
		return nil
	}
	var path []recordKey
	for n != x || i != 0 {
		// Account for every statement, including a declaration that
		// would otherwise be skipped when the result bypasses it.
		if name, ok := n.(*ir.Name); ok {
			if i == 0 {
				return nil
			}
			i--
			local, value := shortDefinition(fn, fn.Body[i])
			if local != name || !linkResult(name.Type()) || !types.IdenticalStrict(name.Type(), value.Type()) {
				return nil
			}
			n = value
			continue
		}
		if call, ok := n.(*ir.CallExpr); ok {
			cost := len(paths[staticTarget(call)])
			if cost > *budget {
				reject(call, "record projection graph exceeds the checked expansion budget")
				return nil
			}
			n = paths.project(fn, call)
			if n == nil {
				return nil
			}
			*budget -= cost
			continue
		}
		base, key := recordStep(n)
		if base == nil || !recordOperand(base.Type()) {
			return nil
		}
		path = append(path, key)
		n = base
	}
	slices.Reverse(path)
	return path
}

// Rebuild each step using the caller's fields. A generic shape can
// have different field objects even when its layout is identical.
func (paths linkPaths) project(fn *ir.Func, call *ir.CallExpr) ir.Node {
	target := staticTarget(call)
	path := paths[target]
	if len(path) == 0 || call.GoDefer || call.DeferAt != nil || call.RType != nil || len(call.KeepAlive) != 0 ||
		call.IsDDD || len(call.Init()) != 0 || len(call.Fun.Init()) != 0 {
		return nil
	}
	sig := target.Type()
	i := firstDataParam(target)
	if len(call.Args) != i+1 || i != 0 && !(&checker{fn: fn}).dictionaryArg(call, target, call.Args[0]) {
		return nil
	}
	if sel, ok := call.Fun.(*ir.SelectorExpr); ok {
		if sig.Recv() == nil || sel.Selection == nil || sel.Selection.Nname != target.Nname ||
			!types.IdenticalStrict(sel.X.Type(), sig.Recv().Type) {
			return nil
		}
	} else if call.Fun != target.Nname {
		return nil
	}
	t := sig.RecvParams()[i].Type
	arg := call.Args[i]
	if !types.Identical(t, arg.Type()) {
		return nil
	}
	for _, key := range path {
		u := arg.Type()
		if t.IsPtr() && u.IsPtr() {
			t, u = t.Elem(), u.Elem()
		}
		if key.field != nil {
			if !t.IsStruct() || !u.IsStruct() {
				return nil
			}
			j := slices.Index(t.Fields(), key.field)
			if j < 0 || j >= u.NumFields() || key.field.Sym != u.Field(j).Sym || key.field.Offset != u.Field(j).Offset {
				return nil
			}
			arg = typecheck.DotField(call.Pos(), arg, j)
			t = key.field.Type
		} else {
			if !t.IsArray() || !u.IsArray() || t.NumElem() != u.NumElem() || !arg.Type().IsArray() {
				return nil
			}
			arg = typecheck.Expr(ir.NewIndexExpr(call.Pos(), arg, ir.NewInt(call.Pos(), key.index)))
			t = t.Elem()
		}
		if !types.Identical(t, arg.Type()) {
			return nil
		}
	}
	if !types.IdenticalStrict(arg.Type(), call.Type()) {
		return nil
	}
	return arg
}

// An enclosing operation consumes all operands before it can change
// any link. Check the operands together, including those in a tuple
// call that the front end has moved to a temporary assignment.
// Require the same simple destination paths as shared record stores.
// No call or receive on the left may compete with the projected reads.
func (paths linkPaths) consumer(fn *ir.Func, stmt ir.Node) ir.Node {
	var rhs ir.Node
	switch as := stmt.(type) {
	case *ir.AssignStmt:
		if snapshotPlace(as.X) {
			rhs = as.Y
		}
	case *ir.AssignListStmt:
		for _, dst := range as.Lhs {
			if !snapshotPlace(dst) {
				return stmt
			}
		}
		if len(as.Rhs) > 0 {
			if inner := resultCallInit(as.Rhs[0]); inner != nil && len(inner.Rhs) == 1 {
				call, ok := inner.Rhs[0].(*ir.CallExpr)
				if ok && staticTarget(call) != nil && verifiedResultTemps(fn, call.Fun.Type(), inner, as.Rhs) {
					rhs = call
				}
			}
		}
	}
	if rhs != nil && len(rhs.Init()) == 0 {
		if rhs.Op() == ir.OCOPY {
			return rhs
		}
		if call, ok := rhs.(*ir.CallExpr); ok && !call.GoDefer && staticTarget(call) != nil && paths[staticTarget(call)] == nil {
			return call
		}
	}
	return stmt
}

// A call sequences the field read before later calls and receives.
// Expose the path only when no other operand can change that ordering.
// Keep each path at its original site, including in a short circuit.
func (paths linkPaths) expand(fn *ir.Func, stmt ir.Node) {
	switch n := stmt.(type) {
	case *ir.IfStmt:
		stmt = n.Cond
	case *ir.ForStmt:
		if n.Cond == nil {
			return
		}
		stmt = n.Cond
	default:
		switch stmt.Op() {
		case ir.OAS, ir.OAS2:
			stmt = paths.consumer(fn, stmt)
		case ir.OASOP, ir.OPRINT, ir.OPRINTLN, ir.OCALLFUNC, ir.ORETURN, ir.OCOPY:
		default:
			return
		}
	}
	found := false
	if ir.Any(stmt, func(n ir.Node) bool {
		if n == stmt || n.Op() == ir.ODCL {
			return false
		}
		if len(n.Init()) != 0 {
			return true
		}
		if c, ok := n.(*ir.CallExpr); ok {
			found = true
			return c.Op() != ir.OCALLFUNC || paths[staticTarget(c)] == nil
		}
		switch n.Op() {
		case ir.ORECV, ir.OCOPY, ir.OCLEAR, ir.OAS, ir.OAS2, ir.OASOP, ir.OAS2FUNC, ir.OCLOSURE:
			return true
		}
		return false
	}) || !found {
		return
	}
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		ir.EditChildren(n, edit)
		if call, ok := n.(*ir.CallExpr); ok {
			if x := paths.project(fn, call); x != nil {
				if root := recordBase(x); root != nil && root.Canonical().Class == ir.PAUTO {
					return x
				}
			}
			reject(call, "record projection requires a direct path from a local record")
		}
		return n
	}
	ir.EditChildren(stmt, edit)
}

func lowerLinkPaths(pkg *ir.Package) {
	var candidates []*ir.Func
	params := make(map[*ir.Func]*ir.Name)
	var size int
	for _, fn := range pkg.Funcs {
		if x := linkParam(fn); x != nil {
			candidates = append(candidates, fn)
			params[fn] = x
			size += recordCost(fn)
		}
	}
	if len(candidates) == 0 {
		return
	}

	// As for record transfers, bound duplication through diamonds.
	// A cycle in the data is fine. A recursive call has no finite path.
	budget := 8 * size
	paths := make(linkPaths)
	ir.VisitFuncsBottomUp(candidates, func(group []*ir.Func, recursive bool) {
		if recursive {
			return
		}
		for _, fn := range group {
			param := params[fn]
			if param == nil {
				continue
			}
			ir.WithFunc(fn, func() {
				if path := paths.resolve(fn, param, &budget); path != nil {
					paths[fn] = path
					markTemplate(pkg, fn)
				}
			})
		}
	})
	if len(paths) == 0 {
		return
	}
	// Direct instantiations call the shape. A reachable wrapper would
	// allow a function value to hide the originating path.
	discardUnusedWrappers(pkg, func(fn *ir.Func) bool {
		return ir.Any(fn, func(n ir.Node) bool { return paths[directTarget(n)] != nil && directTarget(n).Type().HasShape() })
	})
	for _, fn := range pkg.Funcs {
		if paths[fn] != nil {
			continue
		}
		ir.WithFunc(fn, func() {
			new(lexicalScope).walk(fn.Body, func(stmt ir.Node, _ *lexicalScope) {
				paths.expand(fn, stmt)
			})
		})
	}
}
