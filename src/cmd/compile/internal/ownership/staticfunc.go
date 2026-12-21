// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// ResolveStaticFunctions exposes direct calls before template selection.
// A private variable holding a fixed function has no mutable environment.
// Check its uses before dropping any declaration or specializing callers.
func ResolveStaticFunctions(pkg *ir.Package) {
	for _, init := range pkg.Inits {
		if !init.IsPackageInit() {
			continue
		}
		bindings := staticBindings(init)
		if len(bindings) == 0 {
			return
		}

		// A later write, even from a closure or an unselected function,
		// invalidates the binding. Taking the address would also allow
		// an indirect replacement. Include hidden operands in this walk.
		var check func(ir.Node) bool
		check = func(n ir.Node) bool {
			directWrites(n, func(x *ir.Name) {
				if x.Defn != n {
					delete(bindings, x)
				}
			})
			if addr, ok := n.(*ir.AddrExpr); ok {
				if x, ok := addr.X.(*ir.Name); ok {
					delete(bindings, x)
				}
			}
			return ir.DoChildrenWithHidden(n, check)
		}
		for _, fn := range pkg.Funcs {
			for _, stmt := range fn.Body {
				check(stmt)
			}
		}
		if len(bindings) == 0 {
			return
		}

		// Rewrite the operands only. All checks on calls, callback
		// arguments, return values and worker launches still apply.
		init.Body = slices.DeleteFunc(init.Body, func(n ir.Node) bool {
			as, ok := n.(*ir.AssignStmt)
			if !ok {
				return false
			}
			x, _ := as.X.(*ir.Name)
			return bindings[x] != nil && x.Defn == as
		})
		pkg.Externs = slices.DeleteFunc(pkg.Externs, func(x *ir.Name) bool { return bindings[x] != nil })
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
		for _, fn := range pkg.Funcs {
			for i, stmt := range fn.Body {
				fn.Body[i] = edit(stmt)
			}
		}
		return
	}
}

// An earlier initializer that runs user code might observe a nil
// function through dynamic dispatch. Only consider a prefix of inert
// declarations. An alias copies the function value at its declaration.
func staticBindings(init *ir.Func) map[*ir.Name]*ir.Name {
	var bindings map[*ir.Name]*ir.Name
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
		if x.Addrtaken() || ir.IsBlank(x) || types.IsExported(x.Sym().Name) || !types.Identical(x.Type(), target.Type()) {
			continue
		}
		if bindings == nil {
			bindings = make(map[*ir.Name]*ir.Name)
		}
		bindings[x] = target
	}
	return bindings
}
