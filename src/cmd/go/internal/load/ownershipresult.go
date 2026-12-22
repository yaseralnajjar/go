// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package load

import (
	"go/ast"
	"go/token"
)

// The package containing a selected method need not be a direct
// import. Record names only, so a result can be followed through
// aliases and further method calls without retaining the syntax tree.
// These edges can request bodies. Only the compiler can certify them.
func (g templateGraph) recordResults(p *Package, d ast.Decl, imports map[string]*Package, dots []*Package) {
	connect := func(key templateFunc, expr ast.Expr) {
		u := g[key]
		for {
			switch t := ast.Unparen(expr).(type) {
			case *ast.StarExpr:
				expr = t.X
				continue
			case *ast.IndexExpr:
				expr = t.X
				continue
			case *ast.IndexListExpr:
				expr = t.X
				continue
			case *ast.Ident:
				u.results = append(u.results, templateFunc{p, t.Name})
				if t.IsExported() {
					for _, dep := range dots {
						u.results = append(u.results, templateFunc{dep, t.Name})
					}
				}
			case *ast.SelectorExpr:
				id, ok := ast.Unparen(t.X).(*ast.Ident)
				if !ok || imports[id.Name] == nil {
					return
				}
				u.results = append(u.results, templateFunc{imports[id.Name], t.Sel.Name})
			default:
				return
			}
			g[key] = u
			return
		}
	}
	switch d := d.(type) {
	case *ast.GenDecl:
		if d.Tok != token.TYPE {
			return
		}
		for _, spec := range d.Specs {
			if t, ok := spec.(*ast.TypeSpec); ok && t.Assign.IsValid() {
				connect(templateFunc{p, t.Name.Name}, t.Type)
			}
		}
	case *ast.FuncDecl:
		if !d.Name.IsExported() {
			return
		}
		key := templateFunc{p, d.Name.Name}
		if d.Recv != nil {
			key.name = "." + key.name
			if len(d.Recv.List) == 1 {
				recv := ast.Unparen(d.Recv.List[0].Type)
				if ptr, ok := recv.(*ast.StarExpr); ok {
					recv = ast.Unparen(ptr.X)
				}
				if id, ok := recv.(*ast.Ident); ok {
					t := templateFunc{p, id.Name}
					u := g[t]
					u.declares = append(u.declares, key.name)
					g[t] = u
				}
			}
		}
		if d.Type.Results != nil {
			for _, result := range d.Type.Results.List {
				connect(key, result.Type)
			}
		}
	}
}
