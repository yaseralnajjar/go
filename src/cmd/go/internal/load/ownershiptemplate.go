// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package load

import (
	"go/ast"
	"maps"
	"slices"
)

// A helper in another package can call a method on an argument
// supplied by main. The helper source might contain the only selector
// for that method. Keep method names separate from function names.
type templateFunc struct {
	pkg  *Package
	name string
}

type templateUses struct {
	methods []string
	forward []templateFunc
}

type templateGraph map[templateFunc]templateUses

// Consider exported functions with named parameters. Type information
// is unavailable to the loader, so retain all possible destinations of
// a forwarded argument. The compiler still has to check the exact call.
func (g templateGraph) record(p *Package, f *ast.File, imports map[string]*Package, dots []*Package) {
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || !fn.Name.IsExported() || fn.Body == nil || fn.Type.TypeParams != nil {
			continue
		}
		params := make(map[string]bool)
		for _, field := range fn.Type.Params.List {
			for _, name := range field.Names {
				params[name.Name] = true
			}
		}
		if len(params) == 0 {
			continue
		}
		param := func(e ast.Expr) bool {
			id, ok := ast.Unparen(e).(*ast.Ident)
			return ok && params[id.Name]
		}
		var u templateUses
		for n := range ast.Preorder(fn.Body) {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				continue
			}
			switch fun := ast.Unparen(call.Fun).(type) {
			case *ast.SelectorExpr:
				if !fun.Sel.IsExported() {
					continue
				}
				if param(fun.X) {
					u.methods = append(u.methods, "."+fun.Sel.Name)
				}
				id, ok := ast.Unparen(fun.X).(*ast.Ident)
				if ok && imports[id.Name] != nil && slices.ContainsFunc(call.Args, param) {
					u.forward = append(u.forward, templateFunc{imports[id.Name], fun.Sel.Name})
				}
			case *ast.Ident:
				if fun.IsExported() && slices.ContainsFunc(call.Args, param) {
					u.forward = append(u.forward, templateFunc{p, fun.Name})
					for _, dep := range dots {
						u.forward = append(u.forward, templateFunc{dep, fun.Name})
					}
				}
			}
		}
		if len(u.methods)+len(u.forward) != 0 {
			g[templateFunc{p, fn.Name.Name}] = u
		}
	}
}

func (g templateGraph) retainMethods(app *Package, uses map[*Package]map[string]bool) {
	var work []templateFunc
	for _, dep := range app.Internal.Imports {
		for name := range uses[dep] {
			work = append(work, templateFunc{dep, name})
		}
	}
	seen := make(map[templateFunc]bool)
	methods := make(map[string]bool)
	for len(work) > 0 {
		f := work[0]
		work = work[1:]
		if seen[f] {
			continue
		}
		seen[f] = true
		u := g[f]
		for _, name := range u.methods {
			methods[name] = true
		}
		work = append(work, u.forward...)
	}
	for _, dep := range app.Internal.Imports {
		if uses[dep] != nil {
			maps.Copy(uses[dep], methods)
		}
	}
}
