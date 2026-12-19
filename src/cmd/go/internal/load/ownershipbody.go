// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package load

import "go/ast"

// unusedOwnershipBodies finds ordinary package functions whose bodies
// cannot introduce a dependency selector. All declarations and signatures
// remain visible. The compiler separately checks the typed references and
// requires an ownership summary for every retained cross-package call.
//
// Reachability starts at requested names and every declaration the loader
// cannot exclude, including initializers, methods and generic templates.
// An identifier anywhere in a reachable body can refer to a package
// function. Overestimate shadowing and selectors rather than resolving
// names a second time in the build driver.
func unusedOwnershipBodies(files []*ast.File, directives map[*ast.File]bool, roots map[string]bool) map[*ast.BlockStmt]bool {
	candidates := make(map[string]*ast.BlockStmt)
	for _, file := range files {
		if directives[file] {
			continue
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Recv != nil || fn.Type.TypeParams != nil {
				continue
			}
			name := fn.Name.Name
			if name != "init" && name != "_" && !roots[name] {
				candidates[name] = fn.Body
			}
		}
	}
	if len(candidates) == 0 {
		return nil
	}

	unused := make(map[*ast.BlockStmt]bool, len(candidates))
	for _, body := range candidates {
		unused[body] = true
	}
	var work []*ast.BlockStmt
	visit := func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			if body := candidates[id.Name]; body != nil && unused[body] {
				delete(unused, body)
				work = append(work, body)
			}
		}
		return len(unused) != 0
	}
	for _, file := range files {
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil && candidates[fn.Name.Name] == fn.Body {
				ast.Inspect(fn.Type, visit)
			} else {
				ast.Inspect(decl, visit)
			}
		}
	}
	for len(work) > 0 && len(unused) > 0 {
		body := work[len(work)-1]
		work = work[:len(work)-1]
		ast.Inspect(body, visit)
	}
	return unused
}

// The importer is type checked in full, even where no code will be
// emitted. Most dependencies export every signature. When noder can
// remove an import (see selectOwnershipDecls), it can also omit whole
// functions. Keep names used only for type checking in those packages.
func ownershipMayOmitDecls(p *Package) bool {
	for _, path := range p.Internal.RawImports {
		if path == "unsafe" || p.Standard && (path == "runtime" || path == "internal/race") {
			return true
		}
	}
	return false
}
