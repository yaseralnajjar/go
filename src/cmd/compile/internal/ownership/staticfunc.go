// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"maps"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// ImportStaticFunction checks the declaration reached by an archived
// function binding. A variable cannot introduce a new call convention.
func ImportStaticFunction(pkg *ir.Package, x, target *ir.Name) bool {
	if x == nil || x.Type() == nil || x.Type().Kind() != types.TFUNC || x.Sym() == nil ||
		target == nil || target.Type() == nil || target.Type().Kind() != types.TFUNC || target.Sym() == nil ||
		x.Class != ir.PEXTERN || !types.IsExported(x.Sym().Name) || x.Sym().Pkg != target.Sym().Pkg ||
		x.Sym().Pkg == nil || x.Sym().Pkg == types.LocalPkg || x.Sym().Linkname != "" ||
		!directFunction(target) || target.Func.OClosure != nil || !types.Identical(x.Type(), target.Type()) {
		return false
	}
	if _, ok := pkg.OwnershipSummaries[target.Func]; !ok && !pkg.OwnershipTemplates[target.Func] {
		return false
	}
	saveStaticFunction(pkg, x, target)
	return true
}

// Intrinsics can have deliberately different indirect-call behavior.
// In particular, a mandatory intrinsic may have a panic stub as its
// Go implementation. Preserve the original use for verifyIntrinsicCalls.
func directFunction(x *ir.Name) bool {
	return x.Class == ir.PFUNC && x.Func != nil && x.Func.Nname == x && x.Sym().Linkname == "" &&
		!x.Func.IsClosure() && !x.Func.Wrapper() && !x.Func.Dupok() &&
		x.Type().Recv() == nil && !x.Type().HasShape() && !ir.IsIntrinsicSym(x.Sym())
}

func saveStaticFunction(pkg *ir.Package, x, target *ir.Name) {
	if pkg.OwnershipStaticFuncs == nil {
		pkg.OwnershipStaticFuncs = make(map[*ir.Name]*ir.Name)
	}
	pkg.OwnershipStaticFuncs[x] = target
}

type staticFunctions map[*ir.Name]*ir.Name

// ResolveStaticFunctions exposes direct calls before template selection.
// Check all uses before dropping a definition or specializing callers.
func ResolveStaticFunctions(pkg *ir.Package) {
	bindings := staticFunctions(maps.Clone(pkg.OwnershipStaticFuncs))
	var initializer *ir.Func
	for _, fn := range pkg.Inits {
		if fn.IsPackageInit() {
			initializer = fn
			bindings = staticBindings(fn, bindings)
			break
		}
	}
	if len(bindings) != 0 {
		if !bindings.checkUses(pkg.Funcs, pkg.OwnershipStaticFuncs) {
			return
		}
		bindings.replace(pkg, initializer)
	}
	for _, fn := range pkg.Funcs {
		resolveLocalFunctions(fn)
	}
}

// ResolveTemplateFunctions runs the same checks on fresh copies of
// serialized bodies. No new initialization proof is possible here.
func ResolveTemplateFunctions(pkg *ir.Package, funcs []*ir.Func) {
	bindings := staticFunctions(pkg.OwnershipStaticFuncs)
	if len(bindings) != 0 {
		if !bindings.checkUses(funcs, bindings) {
			return
		}
		bindings.replaceUses(funcs)
	}
	for _, fn := range funcs {
		resolveLocalFunctions(fn)
	}
}

func (bindings staticFunctions) checkUses(funcs []*ir.Func, confirmed staticFunctions) bool {
	valid := true
	// Include unselected functions, closures and hidden operands.
	// An importer cannot invalidate a promise made to other packages.
	invalidate := func(x *ir.Name) {
		if bindings[x] == nil {
			return
		}
		if confirmed[x] != nil {
			valid = false
			reject(x, "cannot replace or take the address of an imported static function binding")
			return
		}
		delete(bindings, x)
	}
	var check func(ir.Node) bool
	check = func(n ir.Node) bool {
		directWrites(n, func(x *ir.Name) {
			if x.Defn != n {
				invalidate(x)
			}
		})
		if addr, ok := n.(*ir.AddrExpr); ok {
			if x, ok := addr.X.(*ir.Name); ok {
				invalidate(x)
			}
		}
		return ir.DoChildrenWithHidden(n, check)
	}
	for _, fn := range funcs {
		for _, stmt := range fn.Body {
			check(stmt)
		}
	}
	return valid
}

func (bindings staticFunctions) replace(pkg *ir.Package, initializer *ir.Func) {
	for x, target := range bindings {
		if x.Sym().Pkg == types.LocalPkg && types.IsExported(x.Sym().Name) {
			saveStaticFunction(pkg, x, target)
		}
	}
	if initializer != nil {
		initializer.Body = slices.DeleteFunc(initializer.Body, func(n ir.Node) bool {
			as, ok := n.(*ir.AssignStmt)
			if !ok {
				return false
			}
			x, _ := as.X.(*ir.Name)
			return bindings[x] != nil && x.Defn == as
		})
	}
	pkg.Externs = slices.DeleteFunc(pkg.Externs, func(x *ir.Name) bool { return bindings[x] != nil })
	bindings.replaceUses(pkg.Funcs)
}

func (bindings staticFunctions) replaceUses(funcs []*ir.Func) {
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if x, ok := n.(*ir.Name); ok {
			if target := bindings[x]; target != nil {
				return target
			}
			return x
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	for _, fn := range funcs {
		for i, stmt := range fn.Body {
			fn.Body[i] = edit(stmt)
		}
	}
}

// An earlier initializer that runs user code might observe a nil
// function through dynamic dispatch. Only consider a prefix of inert
// declarations. An alias copies the function value at its declaration.
func staticBindings(init *ir.Func, bindings staticFunctions) staticFunctions {
	for _, stmt := range init.Body {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || as.Op() != ir.OAS || len(as.Init()) != 0 || as.Y == nil || len(as.Y.Init()) != 0 {
			break
		}
		x, ok := as.X.(*ir.Name)
		if !ok || x.Defn != as || x.Class != ir.PEXTERN || x.Sym().Pkg != types.LocalPkg || x.Sym().Linkname != "" || x.Embed != nil {
			break
		}
		var target *ir.Name
		if staticFunction(as.Y) {
			switch y := as.Y.(type) {
			case *ir.Name:
				target = y
			case *ir.ClosureExpr:
				target = y.Func.Nname
			}
		} else if y, ok := as.Y.(*ir.Name); ok {
			target = bindings[y]
		}
		if target == nil {
			if !inertValue(as.Y, nil) {
				break
			}
			continue
		}
		// An exported binding must relocate to a named declaration
		// in its own package. A private alias can also hold a literal
		// or copy the value of an imported binding.
		if types.IsExported(x.Sym().Name) && (target.Sym().Pkg != types.LocalPkg || target.Func.OClosure != nil) {
			continue
		}
		if !directFunction(target) || x.Addrtaken() || ir.IsBlank(x) || !types.Identical(x.Type(), target.Type()) {
			continue
		}
		if bindings == nil {
			bindings = make(staticFunctions)
		}
		bindings[x] = target
	}
	return bindings
}
