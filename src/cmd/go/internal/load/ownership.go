// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package load

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"slices"
	"strconv"
	"strings"

	"cmd/go/internal/fsys"
)

// ownershipRoots collects the union of possible uses by direct importers.
// A requested library has unknown future callers, so check its entire
// body. Its dependencies, like those of a command, are built for the
// current graph. A later client gets its own set of import roots, which
// participates in the action ID of every selected dependency.
// On incomplete input, leave every package complete.
func ownershipRoots(pkgs []*Package, checked map[*Package]bool) {
	uses := make(map[*Package]map[string]bool)
	templates := make(templateGraph)
	// A standard package can be shared by the application and the
	// implicit runtime dependency tree. Those importers need the same
	// archive, including escape information for every function they use.
	// Only add roots to checked packages.
	all := PackageList(pkgs)
	for _, p := range all {
		if len(p.CgoFiles)+len(p.SwigFiles)+len(p.SwigCXXFiles) != 0 {
			return
		}
		deps := make(map[string]*Package)
		for i, path := range p.Internal.RawImports {
			if i >= len(p.Internal.Imports) {
				return
			}
			dep := p.Internal.Imports[i]
			if checked[dep] && dep.Name != "main" {
				deps[path] = dep
				if uses[dep] == nil {
					uses[dep] = make(map[string]bool)
				}
			}
		}
		if len(deps) == 0 && (!checked[p] || p.Name == "main") {
			continue
		}
		// A method selection can occur in a file with no import of the
		// receiver's package. Collect the names across the caller, keeping
		// them distinct from package-level identifiers. The compiler
		// resolves the receiver and validates the selected declaration.
		methods := make(map[string]bool)
		for _, file := range p.mkAbs(slices.Clone(p.GoFiles)) {
			src, err := fsys.ReadFile(file)
			if err != nil {
				return
			}
			f, err := parser.ParseFile(token.NewFileSet(), file, src, parser.SkipObjectResolution)
			if err != nil {
				return
			}
			ownershipUses(p, f, deps, uses, methods, templates)
		}
		for _, dep := range deps {
			maps.Copy(uses[dep], methods)
		}
	}
	// An imported helper can supply a receiver from one of its own
	// dependencies, even when the command never imports that package.
	// Resolve selectors at each call boundary in dependency order.
	for _, p := range all {
		if checked[p] {
			templates.retainMethods(p, uses)
		}
	}
	// A library can be both an explicit target and a dependency.
	// Keep its full archive even when another target imports it.
	for _, p := range pkgs {
		delete(uses, p)
	}
	for p, names := range uses {
		fields := append([]string{"ownershiproots"}, slices.Sorted(maps.Keys(names))...)
		p.Internal.OwnershipRoots = strings.Join(fields, " ") + "\n"
	}
}

// A reference to an exported function is a selector on a file-local import
// name or an identifier supplied by a dot import. Overestimate shadowed
// references. Only the compiler can decide which bodies may be omitted.
func ownershipUses(p *Package, f *ast.File, deps map[string]*Package, uses map[*Package]map[string]bool, methods map[string]bool, templates templateGraph) {
	names := make(map[string]*Package)
	var dots []*Package
	for _, spec := range f.Imports {
		path, _ := strconv.Unquote(spec.Path.Value)
		dep := deps[path]
		if dep == nil {
			continue
		}
		name := dep.Name
		if spec.Name != nil {
			name = spec.Name.Name
		}
		switch name {
		case "_":
		case ".":
			dots = append(dots, dep)
		default:
			names[name] = dep
		}
	}
	if p.Name != "main" {
		templates.record(p, f, names, dots)
	}
	// A selector on an unshadowed import cannot be a method call.
	// A binding would need an identifier outside selectors and imports.
	// Count any such occurrence as possible shadowing, even when the
	// declaration would only affect part of the file.
	unshadowed := maps.Clone(names)
	ast.PreorderStack(f, nil, func(n ast.Node, stack []ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && unshadowed[id.Name] != nil {
			switch stack[len(stack)-1].(type) {
			case *ast.ImportSpec, *ast.SelectorExpr:
			default:
				delete(unshadowed, id.Name)
			}
		}
		return len(unshadowed) != 0
	})

	for n := range ast.Preorder(f) {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if x, ok := n.X.(*ast.Ident); ok && names[x.Name] != nil {
				uses[names[x.Name]][n.Sel.Name] = true
				if unshadowed[x.Name] != nil {
					continue
				}
			}
			if n.Sel.IsExported() {
				methods["."+n.Sel.Name] = true
			}
		case *ast.Ident:
			if len(dots) != 0 && n.IsExported() {
				for _, dep := range dots {
					uses[dep][n.Name] = true
				}
			}
		}
	}
}
