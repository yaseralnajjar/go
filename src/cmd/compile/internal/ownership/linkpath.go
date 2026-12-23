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
// This signature only requests a body. It never certifies a borrow.
func linkSignature(fn *ir.Func) bool {
	t := fn.Type()
	args := t.RecvParams()
	return len(args) == 1 && !t.HasShape() && !t.IsVariadic() &&
		args[0].Type.IsPtr() && args[0].Type.Elem().IsStruct() &&
		t.NumResults() == 1 && t.Result(0).Type.IsPtr()
}

type linkPaths map[*ir.Func][]recordKey

// Use recordStep both here and when the graph is split. Reject implicit
// initializers, dynamic indices and bodies that do anything except read
// a path from the sole data parameter.
func linkPath(fn *ir.Func) []recordKey {
	if len(fn.Body) != 1 || fn.Sym().Linkname != "" || fn.Pragma&^ir.Noinline != 0 || ir.IsIntrinsicSym(fn.Sym()) {
		return nil
	}
	sig := fn.Type()
	if shapeBody(fn) {
		if sig.IsVariadic() || sig.NumParams() != 2 || sig.NumResults() != 1 || !sig.Result(0).Type.IsPtr() {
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
	n := singleReturn(fn.Body[0])
	if n == nil || !types.IdenticalStrict(n.Type(), sig.Result(0).Type) {
		return nil
	}
	var path []recordKey
	for n != x {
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
	root := recordBase(arg)
	if root == nil || root.Canonical().Class != ir.PAUTO || !types.Identical(t, arg.Type()) {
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
		case ir.OAS, ir.OAS2, ir.OASOP, ir.OPRINT, ir.OPRINTLN, ir.OCALLFUNC, ir.ORETURN:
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
				return x
			}
			reject(call, "record projection requires a direct path from a local record")
		}
		return n
	}
	ir.EditChildren(stmt, edit)
}

func lowerLinkPaths(pkg *ir.Package) {
	paths := make(linkPaths)
	for _, fn := range pkg.Funcs {
		if path := linkPath(fn); path != nil {
			paths[fn] = path
			markTemplate(pkg, fn)
		}
	}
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
