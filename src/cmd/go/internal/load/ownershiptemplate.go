// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package load

import (
	"go/ast"
	"go/token"
	"slices"
	"strings"
)

// A helper in another package can call a method on an argument
// supplied by its caller. The helper source might contain the only selector
// for that method. Keep method names separate from function names.
type templateFunc struct {
	pkg  *Package
	name string
}

type templateUses struct {
	defined bool   // defined non-generic type
	result  string // sole local named result
	methods []string
	forward []templateFunc
	results []resultEdge
}

type templateGraph map[templateFunc]templateUses

// Include private helpers reached from an exported function. Type information
// is unavailable to the loader, so retain all possible destinations of
// a forwarded argument. The compiler still has to check the exact call.
func (g templateGraph) record(p *Package, f *ast.File, imports map[string]*Package, dots []*Package) {
	for _, d := range f.Decls {
		g.recordResults(p, d, imports, dots)
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Body == nil || fn.Type.TypeParams != nil {
			continue
		}
		key := templateFunc{p, fn.Name.Name}
		// A pointer receiver or parameter may carry the dispatched
		// interface in a field. A private method can be the only place
		// that calls it. Keep that edge separate from a direct call on
		// an interface parameter, even when the method names coincide.
		records := make(map[string]bool)
		params := make(map[string]bool)
		if fn.Recv != nil {
			key.name = "." + key.name
			if len(fn.Recv.List) == 1 && fn.Name.IsExported() {
				key.name = receiverName(fn.Recv.List[0].Type) + key.name
			}
			for _, field := range fn.Recv.List {
				if _, ok := ast.Unparen(field.Type).(*ast.StarExpr); ok {
					for _, name := range field.Names {
						records[name.Name] = true
					}
				}
			}
		}
		for _, field := range fn.Type.Params.List {
			// A type alias can hide either a pointer or an interface.
			_, ptr := ast.Unparen(field.Type).(*ast.StarExpr)
			named := false
			switch ast.Unparen(field.Type).(type) {
			case *ast.Ident, *ast.SelectorExpr:
				named = true
			}
			for _, name := range field.Names {
				if ptr || named {
					records[name.Name] = true
				}
				if fn.Recv == nil || named && len(fn.Type.Params.List) == 1 && len(field.Names) == 1 {
					params[name.Name] = true
				}
			}
		}
		if len(params) == 0 && len(records) == 0 {
			continue
		}
		record := func(e ast.Expr) bool {
			id, ok := ast.Unparen(e).(*ast.Ident)
			return ok && records[id.Name]
		}
		param := func(e ast.Expr) bool {
			id, ok := ast.Unparen(e).(*ast.Ident)
			return ok && params[id.Name]
		}
		// An unresolved call reaches the separate receiver entries
		// through the group built by recordResults.
		u := g[key]
		ast.PreorderStack(fn.Body, nil, func(n ast.Node, stack []ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch fun := ast.Unparen(call.Fun).(type) {
			case *ast.SelectorExpr:
				if record(fun.X) {
					u.forward = append(u.forward, templateFunc{p, "." + fun.Sel.Name})
				}
				if !fun.Sel.IsExported() {
					return true
				}
				receiver, _ := ast.Unparen(fun.X).(*ast.Ident)
				field, _ := ast.Unparen(fun.X).(*ast.SelectorExpr)
				if field != nil && record(field.X) || param(fun.X) || receiver != nil && testedReceiver(stack, receiver.Name, param) {
					u.methods = append(u.methods, "."+fun.Sel.Name)
				}
				if id := receiver; id != nil && imports[id.Name] != nil && slices.ContainsFunc(call.Args, param) {
					u.forward = append(u.forward, templateFunc{imports[id.Name], fun.Sel.Name})
				}
			case *ast.Ident:
				if slices.ContainsFunc(call.Args, param) {
					u.forward = append(u.forward, templateFunc{p, fun.Name})
					if !fun.IsExported() {
						return true
					}
					for _, dep := range dots {
						u.forward = append(u.forward, templateFunc{dep, fun.Name})
					}
				}
			}
			return true
		})
		if len(u.methods)+len(u.forward) != 0 {
			g[key] = u
		}
	}
}

// A helper can call a method on the value bound by a type test.
// Consult the enclosing tests at the call site. A variable with the
// same name after the statement cannot demand a method on the argument.
// Inside the statement a shadowing declaration can keep an extra method.
// The compiler checks the actual binding and method set.
func testedReceiver(stack []ast.Node, name string, param func(ast.Expr) bool) bool {
	for _, n := range slices.Backward(stack) {
		var stmt ast.Stmt
		switch s := n.(type) {
		case *ast.IfStmt:
			stmt = s.Init
		case *ast.TypeSwitchStmt:
			stmt = s.Assign
		default:
			continue
		}
		as, ok := stmt.(*ast.AssignStmt)
		if !ok || as.Tok != token.DEFINE || len(as.Lhs) == 0 || len(as.Rhs) != 1 {
			continue
		}
		v, ok := as.Lhs[0].(*ast.Ident)
		if !ok || v.Name != name {
			continue
		}
		if test, ok := ast.Unparen(as.Rhs[0]).(*ast.TypeAssertExpr); ok && param(test.X) {
			return true
		}
	}
	return false
}

// When every reference to a function is a direct call with qualified
// package values, its arguments cannot introduce a concrete type from
// an unrelated sibling import. A nil set means an unrestricted use.
// Union all call sites, including those in other files. Shadowing,
// function values, dot imports and unknown expressions keep all roots.
type templateArguments map[templateFunc][]*Package

func (a templateArguments) record(s *ownershipSyntax, f ownershipFile, sel *ast.SelectorExpr, parent ast.Node) {
	id, ok := sel.X.(*ast.Ident)
	if !ok || f.names[id.Name] == nil {
		return
	}
	key := templateFunc{f.names[id.Name], sel.Sel.Name}
	deps, seen := a[key]
	if seen && deps == nil {
		return
	}
	call, ok := parent.(*ast.CallExpr)
	if !ok || call.Fun != sel || !s.qualified[sel] || len(call.Args) == 0 {
		a[key] = nil
		return
	}
	for _, arg := range call.Args {
		x, ok := ast.Unparen(arg).(*ast.SelectorExpr)
		if !ok || !s.qualified[x] {
			a[key] = nil
			return
		}
		p := f.names[x.X.(*ast.Ident).Name]
		if !slices.Contains(deps, p) {
			deps = append(deps, p)
		}
	}
	a[key] = deps
}

// Include aliases, embedded types and forwarded arguments supplied by
// any dependency of the source or the callee. Keep the compiler's full
// method sets. Only the demand for executable bodies is scoped here.
func (a templateArguments) receivers(root templateFunc) map[*Package]bool {
	if a[root] == nil {
		return nil
	}
	seen := make(map[*Package]bool)
	work := append(slices.Clone(a[root]), root.pkg)
	for len(work) > 0 {
		p := work[0]
		work = work[1:]
		if seen[p] {
			continue
		}
		seen[p] = true
		work = append(work, p.Internal.Imports...)
	}
	return seen
}

// Keep selectors local to one importer. A method can be demanded by the
// caller or by a template invoked with a caller-supplied receiver. Results
// can expose additional receiver types and methods can call more templates,
// so resolve both directions together. Visit each declaration once per scope.
func (g templateGraph) retainMethods(caller *Package, calls []templateFunc, uses map[*Package]map[string]bool, arguments templateArguments) {
	type demand struct {
		fn, root templateFunc
	}
	var work []demand
	scopes := make(map[templateFunc]map[*Package]bool)
	seen := make(map[demand]bool)
	selected := make(map[string]bool)
	for _, f := range calls {
		var root templateFunc
		if arguments[f] != nil {
			root = f
			scopes[f] = arguments.receivers(f)
		}
		work = append(work, demand{f, root})
		if strings.HasPrefix(f.name, ".") {
			selected[f.name] = true
		}
	}
	// A result type might be reached before a template selects one of
	// its methods. Hold such candidates until the selector is known.
	waiting := make(map[string][]templateFunc)
	retain := func(p *Package, name string) {
		if uses[p] != nil {
			uses[p][name] = true
			work = append(work, demand{fn: templateFunc{p, name}})
		}
	}
	follow := func(target templateFunc) {
		if strings.HasPrefix(target.name, ".") {
			retain(target.pkg, target.name)
		} else {
			work = append(work, demand{fn: target})
		}
	}
	for len(work) > 0 {
		f := work[0]
		work = work[1:]
		if seen[f] {
			continue
		}
		seen[f] = true
		u := g[f.fn]
		for _, target := range u.forward {
			work = append(work, demand{target, f.root})
		}
		for _, edge := range u.results {
			if edge.selector == "" || selected[edge.selector] {
				follow(edge.target)
			} else {
				waiting[edge.selector] = append(waiting[edge.selector], edge.target)
			}
		}
		for _, name := range u.methods {
			if selected[name] {
				continue
			}
			if scope := scopes[f.root]; scope != nil {
				// Only these packages can declare a method on a
				// supplied value. Do not wake unrelated result edges.
				for dep := range scope {
					if _, ok := g[templateFunc{dep, name}]; ok {
						retain(dep, name)
					}
				}
				continue
			}
			selected[name] = true
			for _, dep := range caller.Internal.Imports {
				retain(dep, name)
			}
			for _, target := range waiting[name] {
				follow(target)
			}
		}
	}
}
