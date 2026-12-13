// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"slices"
)

// selectFunctions retains the transitive local references of every requested
// export and every implicit entry point. Methods, instantiations and wrappers
// may be invoked without naming them at the import site. Keep them all.
func selectFunctions(pkg *ir.Package, roots map[string]bool) {
	if roots == nil || types.LocalPkg.Name == "main" {
		return
	}
	live := make(map[*ir.Func]bool)
	var work []*ir.Func
	add := func(fn *ir.Func) {
		if fn != nil && !live[fn] {
			live[fn] = true
			work = append(work, fn)
		}
	}
	for _, fn := range pkg.Inits {
		add(fn)
	}
	for _, fn := range pkg.Funcs {
		if fn.ClosureParent != nil {
			continue // follow the literal from its enclosing body
		}
		if !concreteBody(fn) || fn.IsPackageInit() || fn.Sym().Linkname != "" ||
			fn.Pragma&^ir.Noinline != 0 || roots[fn.Sym().Name] {
			add(fn)
		}
	}
	var visit func(ir.Node) bool
	visit = func(n ir.Node) bool {
		switch n := n.(type) {
		case *ir.Name:
			if n.Class == ir.PFUNC && n.Sym().Pkg == types.LocalPkg {
				add(n.Func)
			}
		case *ir.ClosureExpr:
			add(n.Func)
		}
		return ir.DoChildrenWithHidden(n, visit)
	}
	for len(work) != 0 {
		fn := work[len(work)-1]
		work = work[:len(work)-1]
		for _, stmt := range fn.Body {
			visit(stmt)
		}
	}
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool {
		if live[fn] {
			return false
		}
		// Preserve type information but emit neither code nor a summary.
		// Importers must have a proof even for a direct scalar call.
		fn.Body = nil
		return true
	})
}

// Private lookup tables can be initialized statically even when no selected
// entry point uses them. Do not treat a table as an addressable scalar in
// place: taking a slice of global storage needs a separate alias proof.
func privateTable(n *ir.Name) bool {
	return n.Class == ir.PEXTERN && n.Sym().Pkg == types.LocalPkg && !types.IsExported(n.Sym().Name) &&
		!n.Addrtaken() && n.Type().IsArray() && !n.Type().HasPointers()
}

func constantTable(lit ir.Node) bool {
	return lit != nil && lit.Op() == ir.OARRAYLIT && !ir.Any(lit, func(n ir.Node) bool {
		switch n.Op() {
		case ir.OARRAYLIT, ir.OSTRUCTLIT, ir.OKEY, ir.OSTRUCTKEY, ir.OLITERAL:
			return len(n.Init()) != 0
		}
		return true
	})
}
