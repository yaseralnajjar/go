// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package load

import (
	"go/ast"
	"go/token"
	"slices"
)

// A source without a name is a qualified package value. Its package
// and transitive imports may supply methods. A named source must first
// be proved concrete against the complete declaration graph. A nil
// slice means an unknown source, even if other calls are fully known.
type argumentSources []templateFunc

type templateArguments map[templateFunc]argumentSources

func addSources[K comparable](all map[K]argumentSources, key K, inputs argumentSources) {
	prev, seen := all[key]
	if !seen || inputs == nil {
		all[key] = inputs
		return
	}
	if prev == nil {
		return
	}
	for _, src := range inputs {
		if !slices.Contains(prev, src) {
			prev = append(prev, src)
		}
	}
	all[key] = prev
}

// Record only direct calls. For a method on a constructor result the
// receiver can supply values too. Include every constructor argument
// and defer the freshness check until the declaring package is known.
func (s *ownershipSyntax) callSources(f ownershipFile, bindings receiverBindings, counts map[string]int, call *ast.CallExpr) {
	sel := call.Fun.(*ast.SelectorExpr)
	inputs := argumentSources{}
	collect := func(args []ast.Expr) bool {
		for _, arg := range args {
			x := ast.Unparen(arg)
			if _, ok := x.(*ast.BasicLit); ok {
				continue
			}
			if ref, ok := x.(*ast.SelectorExpr); ok && s.qualified[ref] {
				dep := f.names[ref.X.(*ast.Ident).Name]
				inputs = append(inputs, templateFunc{pkg: dep})
				continue
			}
			src := s.source(f, bindings, x)
			if src.pkg == nil {
				return false
			}
			inputs = append(inputs, src)
		}
		return true
	}
	if !s.qualified[sel] {
		x := ast.Unparen(sel.X)
		if id, ok := x.(*ast.Ident); ok {
			// Exactly a declaration and this use. A second reference
			// could have changed or published the receiver. Do not
			// follow copies here: they can have other live aliases.
			b := bindings[id.Name]
			if counts[id.Name] != 2 || b.expr == nil || id.Pos() < b.start || id.Pos() >= b.end {
				return
			}
			x = ast.Unparen(b.expr)
		}
		ctor, ok := x.(*ast.CallExpr)
		if !ok || s.receivers[sel].pkg == nil || !collect(ctor.Args) {
			return
		}
	}
	if !collect(call.Args) {
		return
	}
	if s.inputs == nil {
		s.inputs = make(map[*ast.SelectorExpr]argumentSources)
	}
	s.inputs[sel] = inputs
}

// Require construction of a new record in the return statement.
// A shared result, a call to a factory or even a deferred store can
// introduce a receiver unrelated to the arguments of this call.
func freshReceiver(fn *ast.FuncDecl, result string) bool {
	if result == "" || fn.Body == nil || len(fn.Body.List) != 1 {
		return false
	}
	ret, ok := fn.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return false
	}
	x := ast.Unparen(ret.Results[0])
	if ptr, ok := x.(*ast.UnaryExpr); ok && ptr.Op == token.AND {
		x = ast.Unparen(ptr.X)
	}
	lit, ok := x.(*ast.CompositeLit)
	if !ok || receiverName(lit.Type) != result {
		return false
	}
	for _, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			elt = kv.Value
		}
		id, ok := ast.Unparen(elt).(*ast.Ident)
		if !ok || !slices.ContainsFunc(fn.Type.Params.List, func(field *ast.Field) bool {
			return slices.ContainsFunc(field.Names, func(param *ast.Ident) bool { return param.Name == id.Name })
		}) {
			return false
		}
	}
	return true
}

// Keep names rather than syntax trees across packages. Embedded
// fields can promote methods and an interface can hide a value of any
// type. Unknown shapes must keep the unqualified method request.
func valueComponents(expr ast.Expr) []string {
	names := []string{}
	var visit func(ast.Expr) bool
	visit = func(expr ast.Expr) bool {
		switch t := ast.Unparen(expr).(type) {
		case *ast.Ident:
			names = append(names, t.Name)
		case *ast.ArrayType:
			return visit(t.Elt)
		case *ast.StructType:
			for _, f := range t.Fields.List {
				if len(f.Names) == 0 || !visit(f.Type) {
					return false
				}
			}
		default:
			return false
		}
		return true
	}
	if !visit(expr) {
		return nil
	}
	return names
}

// Only recognize predeclared scalar names in type positions and after
// ruling out a package declaration with the same name, including an alias.
func (g templateGraph) scalarType(p *Package, name string) bool {
	if g[templateFunc{p, name}].declared {
		return false
	}
	switch name {
	case "bool", "string", "byte", "rune", "int", "int8", "int16", "int32", "int64",
		"uint", "uint8", "uint16", "uint32", "uint64", "uintptr", "float32", "float64", "complex64", "complex128":
		return true
	}
	return false
}

// Track every named part, including fields passed on by a helper.
// A caller-local method may import another package only in its body.
func (g templateGraph) concreteValue(src templateFunc, types map[templateFunc]bool) bool {
	work := []string{src.name}
	for len(work) != 0 {
		name := work[len(work)-1]
		work = work[:len(work)-1]
		key := templateFunc{src.pkg, name}
		if types[key] {
			continue
		}
		types[key] = true
		t := g[key]
		if t.components == nil {
			return false
		}
		for _, part := range t.components {
			if !g.scalarType(src.pkg, part) {
				work = append(work, part)
			}
		}
	}
	return true
}

type receiverScope struct {
	types    map[templateFunc]bool
	packages map[*Package]bool
}

// A concrete local value cannot introduce methods from sibling
// imports. Include the callee and every possible external source with
// their dependencies. Only executable method demand is affected.
func (g templateGraph) receiverScope(caller *Package, root templateFunc, inputs argumentSources) *receiverScope {
	types := make(map[templateFunc]bool)
	seen := make(map[*Package]bool)
	work := []*Package{root.pkg}
	for _, src := range inputs {
		if src.name != "" {
			if result := g[src].result; result != "" {
				if g.scalarType(src.pkg, result) {
					// A predeclared result carries no method set.
					continue
				}
				src.name = result
			}
			if !g.concreteValue(src, types) {
				return nil
			}
		}
		if src.pkg != caller {
			work = append(work, src.pkg)
		}
	}
	for len(work) > 0 {
		p := work[len(work)-1]
		work = work[:len(work)-1]
		if seen[p] {
			continue
		}
		seen[p] = true
		work = append(work, p.Internal.Imports...)
	}
	return &receiverScope{types, seen}
}
