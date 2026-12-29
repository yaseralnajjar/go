// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

import (
	"cmd/compile/internal/syntax"
	"cmd/compile/internal/types2"
)

// TypeFor is generic, but no dictionary is needed to ask about a
// statically known T. Record the actual type before stenciling, along
// with the TypeOf declaration from the same package.
func (w *writer) ownershipTypeFor(call *syntax.CallExpr) bool {
	fun, ok := syntax.Unparen(call.Fun).(*syntax.IndexExpr)
	if !ok {
		return false
	}
	obj, inst := lookupObj(w.p, fun)
	fn, ok := obj.(*types2.Func)
	if !ok || fn.Name() != "TypeFor" || fn.Pkg() == nil || inst.TypeArgs.Len() != 1 {
		return false
	}
	pkg := fn.Pkg()
	if pkg.Path() != "reflect" && pkg.Path() != "internal/abi" || pkg.Scope().Lookup("TypeFor") != fn {
		return false
	}
	of, ok := pkg.Scope().Lookup("TypeOf").(*types2.Func)
	if !ok || !descriptorSignatures(fn, of, w.p.typeOf(call)) {
		return false
	}
	w.Code(exprOwnershipTypeFor)
	w.pos(call)
	w.obj(of, nil)
	w.typ(inst.TypeArgs.At(0))
	return true
}

func descriptorSignatures(fn, of *types2.Func, result types2.Type) bool {
	a, b := fn.Signature(), of.Signature()
	if a.TypeParams().Len() != 1 || a.Params().Len() != 0 || a.Results().Len() != 1 || !types2.Identical(a.Results().At(0).Type(), result) ||
		b.TypeParams().Len() != 0 || b.Params().Len() != 1 || b.Variadic() || b.Results().Len() != 1 ||
		!types2.Identical(b.Params().At(0).Type(), types2.Universe.Lookup("any").Type()) ||
		!types2.Identical(b.Results().At(0).Type(), result) {
		return false
	}
	t := fn.Pkg().Scope().Lookup("Type")
	if t == nil {
		return false
	}
	want := t.Type()
	if fn.Pkg().Path() == "internal/abi" {
		want = types2.NewPointer(want)
	}
	if !types2.Identical(want, result) {
		return false
	}
	method, _, _ := types2.LookupFieldOrMethod(result, false, fn.Pkg(), "Elem")
	elem, ok := method.(*types2.Func)
	return ok && elem.Signature().Params().Len() == 0 && elem.Signature().Results().Len() == 1 && types2.Identical(elem.Signature().Results().At(0).Type(), result)
}

// The only permitted generic declaration in the static reflection
// archive must project the element of a typed nil pointer to its own T.
// Validate the declaration itself even if it has no callers.
func (pw *pkgWriter) reflectionTypeFor(d *syntax.FuncDecl) bool {
	if d.Name.Value != "TypeFor" || d.Recv != nil || d.Body == nil || len(d.Body.List) != 1 {
		return false
	}
	ret, ok := d.Body.List[0].(*syntax.ReturnStmt)
	if !ok {
		return false
	}
	elem, ok := ret.Results.(*syntax.CallExpr)
	if !ok || len(elem.ArgList) != 0 {
		return false
	}
	sel, ok := elem.Fun.(*syntax.SelectorExpr)
	if !ok || sel.Sel.Value != "Elem" {
		return false
	}
	call, ok := sel.X.(*syntax.CallExpr)
	if !ok || len(call.ArgList) != 1 {
		return false
	}
	of, ok := call.Fun.(*syntax.Name)
	if !ok || of.Value != "TypeOf" {
		return false
	}
	conv, ok := call.ArgList[0].(*syntax.CallExpr)
	if !ok || len(conv.ArgList) != 1 || !pw.typeAndValue(conv.Fun).IsType() {
		return false
	}
	zero, ok := conv.ArgList[0].(*syntax.Name)
	if !ok || pw.info.Uses[zero] != types2.Universe.Lookup("nil") {
		return false
	}
	fn, ok := pw.info.Defs[d.Name].(*types2.Func)
	target, found := pw.info.Uses[of].(*types2.Func)
	return ok && found && target.Pkg() == pw.curpkg && descriptorSignatures(fn, target, pw.typeOf(elem)) &&
		types2.Identical(pw.typeOf(conv), types2.NewPointer(fn.Signature().TypeParams().At(0)))
}

// The native ABI archive supplies layouts. Reject executable imports
// before folding, even if a constant branch would hide a code address.
func (pw *pkgWriter) checkDescriptorUse(n *syntax.Name, obj types2.Object, direct bool) {
	path := obj.Pkg().Path()
	if path != "internal/abi" && path != "reflect" {
		return
	}
	switch x := obj.(type) {
	case *types2.Var:
		if path == "internal/abi" && !x.IsField() {
			pw.errorf(n, "ownership: ABI storage is private to the runtime")
		}
	case *types2.Func:
		if x.Signature().Recv() != nil {
			return // checked after projection
		}
		if x.Name() == "TypeFor" {
			if !direct {
				pw.errorf(n, "ownership: TypeFor requires a direct static query")
			}
		} else if path == "internal/abi" && x.Name() != "TypeOf" {
			pw.errorf(n, "ownership: ABI operation %s requires a checked runtime contract", x.Name())
		}
	}
}
