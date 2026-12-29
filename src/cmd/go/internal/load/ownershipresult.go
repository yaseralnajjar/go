// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package load

import (
	"go/ast"
	"go/token"
)

// A method on a result may be declared several imports away. Keep
// the selector that exposes each type. Embedded fields, indexing and
// aliases expose their targets without a named field selection.
type resultEdge struct {
	selector string
	target   templateFunc
}

// Record names only. The caller may discover a new selector through a
// template after following the result. Only the compiler can validate
// the actual receiver and its effects.
func (g templateGraph) recordResults(p *Package, d ast.Decl, imports map[string]*Package, dots []*Package) {
	add := func(from templateFunc, selector string, to templateFunc) {
		u := g[from]
		u.results = append(u.results, resultEdge{selector, to})
		g[from] = u
	}
	var connect func(templateFunc, string, ast.Expr)
	connect = func(key templateFunc, selector string, expr ast.Expr) {
		// Walk only the type positions from which the caller can
		// obtain a value. In particular an array length, a struct tag
		// or a function parameter cannot supply the result receiver.
		next := func(x ast.Expr) { connect(key, selector, x) }
		// Embedded names can promote selectors. A named field or
		// interface method exposes its type only when selected. For
		// methods the function walk below follows just the results.
		members := func(list *ast.FieldList) {
			for _, f := range list.List {
				if len(f.Names) == 0 {
					next(f.Type)
				}
				for _, name := range f.Names {
					if name.IsExported() {
						connect(key, "."+name.Name, f.Type)
					}
				}
			}
		}
		switch t := ast.Unparen(expr).(type) {
		case *ast.Ident:
			add(key, selector, templateFunc{p, t.Name})
			if t.IsExported() {
				for _, dep := range dots {
					add(key, selector, templateFunc{dep, t.Name})
				}
			}
		case *ast.SelectorExpr:
			if id, ok := ast.Unparen(t.X).(*ast.Ident); ok && imports[id.Name] != nil {
				add(key, selector, templateFunc{imports[id.Name], t.Sel.Name})
			}
		case *ast.StarExpr:
			next(t.X)
		case *ast.IndexExpr:
			next(t.X)
			next(t.Index)
		case *ast.IndexListExpr:
			next(t.X)
			for _, arg := range t.Indices {
				next(arg)
			}
		case *ast.ArrayType:
			next(t.Elt)
		case *ast.MapType:
			next(t.Key)
			next(t.Value)
		case *ast.ChanType:
			if t.Dir&ast.RECV != 0 {
				next(t.Value)
			}
		case *ast.FuncType:
			if t.Results != nil {
				for _, f := range t.Results.List {
					next(f.Type)
				}
			}
		case *ast.StructType:
			members(t.Fields)
		case *ast.InterfaceType:
			members(t.Methods)
		}
	}
	switch d := d.(type) {
	case *ast.GenDecl:
		if d.Tok != token.TYPE {
			return
		}
		for _, spec := range d.Specs {
			t := spec.(*ast.TypeSpec)
			key := templateFunc{p, t.Name.Name}
			u := g[key]
			u.declared = true
			if !t.Assign.IsValid() && t.TypeParams == nil {
				u.defined = true
				u.components = valueComponents(t.Type)
			}
			g[key] = u
			connect(key, "", t.Type)
		}
	case *ast.FuncDecl:
		if !d.Name.IsExported() {
			return
		}
		key := templateFunc{p, d.Name.Name}
		if d.Recv != nil {
			key.name = "." + key.name
			// Include even bodyless methods and methods with no
			// results. The graph also indexes declared method names.
			if _, ok := g[key]; !ok {
				g[key] = templateUses{}
			}
			if len(d.Recv.List) == 1 {
				recv := ast.Unparen(d.Recv.List[0].Type)
				if ptr, ok := recv.(*ast.StarExpr); ok {
					recv = ast.Unparen(ptr.X)
				}
				switch t := recv.(type) {
				case *ast.IndexExpr:
					recv = t.X
				case *ast.IndexListExpr:
					recv = t.X
				}
				if id, ok := ast.Unparen(recv).(*ast.Ident); ok {
					add(templateFunc{p, id.Name}, key.name, key)
				}
				// An unresolved selector visits every receiver. Direct calls
				// visit just the named receiver's transfers and result edges.
				if name := receiverName(d.Recv.List[0].Type); name != "" {
					exact := templateFunc{p, name + key.name}
					group := g[key]
					group.forward = append(group.forward, exact)
					g[key] = group
					key = exact
					if _, ok := g[key]; !ok {
						g[key] = templateUses{}
					}
				}
			}
		}
		if d.Recv == nil && d.Type.TypeParams == nil && d.Type.Results.NumFields() == 1 {
			u := g[key]
			u.result = receiverName(d.Type.Results.List[0].Type)
			u.constructor = freshReceiver(d, u.result)
			g[key] = u
		}
		if d.Type.Results != nil {
			for _, result := range d.Type.Results.List {
				connect(key, "", result.Type)
			}
		}
	}
}
