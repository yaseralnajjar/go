// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package load

import (
	"go/ast"
	"go/token"
	"maps"
	"slices"
)

// A helper in another package can call a method on an argument
// supplied by its caller. The helper source might contain the only selector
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

// Include private helpers reached from an exported function. Type information
// is unavailable to the loader, so retain all possible destinations of
// a forwarded argument. The compiler still has to check the exact call.
func (g templateGraph) record(p *Package, f *ast.File, imports map[string]*Package, dots []*Package) {
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Recv != nil && !fn.Name.IsExported() || fn.Body == nil || fn.Type.TypeParams != nil {
			continue
		}
		key := templateFunc{p, fn.Name.Name}
		if fn.Recv != nil {
			// Only methods with a single named interface argument
			// can be specialized. A type alias can hide that interface.
			args := fn.Type.Params.List
			if len(args) != 1 || len(args[0].Names) != 1 {
				continue
			}
			switch ast.Unparen(args[0].Type).(type) {
			case *ast.Ident, *ast.SelectorExpr:
			default:
				continue
			}
			key.name = "." + key.name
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
		var optional []string
		for _, stmt := range fn.Body.List {
			name := optionalReceiver(stmt, param)
			if name == "" {
				break
			}
			optional = append(optional, name)
		}
		// Several receiver types can share a method name.
		u := g[key]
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
				receiver, _ := ast.Unparen(fun.X).(*ast.Ident)
				if param(fun.X) || receiver != nil && slices.Contains(optional, receiver.Name) {
					u.methods = append(u.methods, "."+fun.Sel.Name)
				}
				if id := receiver; id != nil && imports[id.Name] != nil && slices.ContainsFunc(call.Args, param) {
					u.forward = append(u.forward, templateFunc{imports[id.Name], fun.Sel.Name})
				}
			case *ast.Ident:
				if slices.ContainsFunc(call.Args, param) {
					u.forward = append(u.forward, templateFunc{p, fun.Name})
					if !fun.IsExported() {
						continue
					}
					for _, dep := range dots {
						u.forward = append(u.forward, templateFunc{dep, fun.Name})
					}
				}
			}
		}
		if len(u.methods)+len(u.forward) != 0 {
			g[key] = u
		}
	}
}

// A helper can invoke an optional method through a fresh receiver in
// a leading comma-ok assertion. Keep that selector in the method set.
func optionalReceiver(stmt ast.Stmt, param func(ast.Expr) bool) string {
	guard, ok := stmt.(*ast.IfStmt)
	if !ok {
		return ""
	}
	as, ok := guard.Init.(*ast.AssignStmt)
	if !ok || as.Tok != token.DEFINE || len(as.Lhs) != 2 || len(as.Rhs) != 1 {
		return ""
	}
	v, named := as.Lhs[0].(*ast.Ident)
	test, ok := ast.Unparen(as.Rhs[0]).(*ast.TypeAssertExpr)
	if !ok || !named || !param(test.X) {
		return ""
	}
	return v.Name
}

func (g templateGraph) retainMethods(caller *Package, uses map[*Package]map[string]bool) {
	var work []templateFunc
	for _, dep := range caller.Internal.Imports {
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
			if methods[name] {
				continue
			}
			methods[name] = true
			// A chosen method can forward a second interface into
			// another package, as in Copy, WriteTo and WriteString.
			for _, dep := range caller.Internal.Imports {
				key := templateFunc{dep, name}
				if _, ok := g[key]; ok {
					work = append(work, key)
				}
			}
		}
		work = append(work, u.forward...)
	}
	for _, dep := range caller.Internal.Imports {
		if uses[dep] != nil {
			maps.Copy(uses[dep], methods)
		}
	}
}
