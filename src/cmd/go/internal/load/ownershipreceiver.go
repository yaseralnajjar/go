// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package load

import (
	"go/ast"
	"go/token"
)

// A receiver request names either a type or a function returning a
// single value. Resolve it only after all declarations have been read.
// Until then a selector might refer to an interface or a promoted method.
type receiverRequest struct {
	source templateFunc
	method string
}

func receiverName(x ast.Expr) string {
	if x == nil {
		return ""
	}
	x = ast.Unparen(x)
	if p, ok := x.(*ast.StarExpr); ok {
		x = ast.Unparen(p.X)
	}
	if name, ok := x.(*ast.Ident); ok {
		return name.Name
	}
	return ""
}

// A binding is useful only within the block introducing it. Discard
// ambiguous names even if the shadow occurs in another block. The
// compiler still type checks the package and verifies each call.
type receiverBinding struct {
	expr       ast.Expr
	start, end token.Pos
}

type receiverBindings map[string]receiverBinding

func (bindings receiverBindings) bind(id *ast.Ident, expr ast.Expr, start token.Pos, scope ast.Node) {
	if id.Name == "_" {
		return
	}
	if _, exists := bindings[id.Name]; exists || expr == nil || scope == nil {
		bindings[id.Name] = receiverBinding{}
		return
	}
	bindings[id.Name] = receiverBinding{expr, start, scope.End()}
}

// Index parameters, explicit local declarations and simple initializers.
// A redeclaration, range variable or type-switch binding invalidates
// any previous candidate. Never infer a type from an assignment to an
// existing variable.
func (bindings receiverBindings) record(n ast.Node, stack []ast.Node) {
	parent := func(depth int) ast.Node {
		if depth > len(stack) {
			return nil
		}
		return stack[len(stack)-depth]
	}
	switch n := n.(type) {
	case *ast.FuncDecl:
		// Receiver type parameters are declarations too, even though
		// the parser represents them as indices rather than fields.
		if n.Recv != nil {
			for _, field := range n.Recv.List {
				if receiverName(field.Type) == "" {
					for x := range ast.Preorder(field.Type) {
						if id, ok := x.(*ast.Ident); ok {
							bindings[id.Name] = receiverBinding{}
						}
					}
				}
			}
		}
	case *ast.Field:
		fn, ok := parent(3).(*ast.FuncDecl)
		for _, id := range n.Names {
			if ok && fn.Body != nil && (parent(1) == fn.Type.Params || parent(1) == fn.Type.Results) {
				bindings.bind(id, n.Type, fn.Body.Pos(), fn.Body)
			} else {
				bindings[id.Name] = receiverBinding{}
			}
		}
	case *ast.TypeSpec:
		bindings[n.Name.Name] = receiverBinding{}
	case *ast.ValueSpec:
		scope, _ := parent(3).(*ast.BlockStmt)
		for i, id := range n.Names {
			expr := n.Type
			if expr == nil && len(n.Names) == len(n.Values) {
				expr = n.Values[i]
			}
			if scope == nil {
				expr = nil
			}
			bindings.bind(id, expr, n.End(), scope)
		}
	case *ast.RangeStmt:
		if n.Tok == token.DEFINE {
			for _, lhs := range []ast.Expr{n.Key, n.Value} {
				if id, ok := lhs.(*ast.Ident); ok {
					bindings[id.Name] = receiverBinding{}
				}
			}
		}
	case *ast.AssignStmt:
		if n.Tok != token.DEFINE {
			return
		}
		for _, lhs := range n.Lhs {
			if id, ok := lhs.(*ast.Ident); ok {
				var expr ast.Expr
				scope, _ := parent(1).(*ast.BlockStmt)
				if scope != nil && len(n.Lhs) == 1 && len(n.Rhs) == 1 {
					expr = n.Rhs[0]
				}
				bindings.bind(id, expr, n.End(), scope)
			}
		}
	}
}

// Follow copies through unambiguous declarations only. Each step
// refers to an earlier initializer in the same declaration. Reassignment
// can change the value but cannot change its static type.
func (bindings receiverBindings) origin(x ast.Expr) ast.Expr {
	for {
		x = ast.Unparen(x)
		id, ok := x.(*ast.Ident)
		if !ok {
			return x
		}
		b, bound := bindings[id.Name]
		if !bound {
			return x
		}
		if b.expr == nil || id.Pos() < b.start || id.Pos() >= b.end {
			return nil
		}
		x = b.expr
	}
}

// Resolve a type name or a function with a single named result.
func (s *ownershipSyntax) source(f ownershipFile, bindings receiverBindings, expr ast.Expr) templateFunc {
	x := bindings.origin(expr)
	if addr, ok := x.(*ast.UnaryExpr); ok && addr.Op == token.AND {
		x = bindings.origin(addr.X)
	}
	switch v := x.(type) {
	case *ast.CompositeLit:
		x = v.Type
	case *ast.CallExpr:
		x = v.Fun
	case *ast.StarExpr:
		x = v.X
	}
	if x != nil {
		switch ref := ast.Unparen(x).(type) {
		case *ast.SelectorExpr:
			if s.qualified[ref] {
				return templateFunc{f.names[ref.X.(*ast.Ident).Name], ref.Sel.Name}
			}
		case *ast.Ident:
			// A local type conversion, declaration or constructor can
			// select a method unrelated to any imported receiver. Keep
			// shadowed names and dot imports in the conservative set.
			if _, bound := bindings[ref.Name]; !bound && f.names[ref.Name] == nil && len(f.dots) == 0 {
				return templateFunc{s.pkg, ref.Name}
			}
		}
	}
	return templateFunc{}
}

// Match only a method declared directly on a defined receiver. A type
// alias, field selection or promoted method needs the full result and
// template graph. A constructor's result can have a private name.
func (g templateGraph) methodRoot(r receiverRequest) (templateFunc, bool) {
	t := r.source
	if result := g[t].result; result != "" {
		t.name = result
	}
	key := templateFunc{t.pkg, t.name + r.method}
	_, declared := g[key]
	return key, declared && g[t].defined
}

// Keep an exact method out of the caller's unqualified selector set.
// The method's own calls and results still participate in dispatch.
func (g templateGraph) resolveReceivers(caller *Package, edges *ownershipImports, uses map[*Package]map[string]bool, calls []templateFunc) []templateFunc {
	for r, inputs := range edges.receivers {
		if target, ok := g.methodRoot(r); ok {
			// The local body walk already retains the selected method.
			// Its forwarding edges still matter to the import graph.
			if target.pkg != caller {
				uses[target.pkg][target.name] = true
			}
			if !g[r.source].constructor {
				inputs = nil
			}
			addSources(edges.arguments, target, inputs)
			calls = append(calls, target)
			continue
		}
		for _, dep := range edges.sources {
			uses[dep][r.method] = true
			calls = append(calls, templateFunc{dep, r.method})
		}
	}
	return calls
}
