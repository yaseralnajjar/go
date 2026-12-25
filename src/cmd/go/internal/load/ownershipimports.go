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

// Recompute the edge classification whenever a new root makes a body live.
type ownershipImports struct {
	sources     []*Package                          // direct checked imports for unresolved selectors
	receivers   map[receiverRequest]argumentSources // selectors with a candidate declaring type
	arguments   templateArguments                   // imported values passed to direct calls
	bootstrap   map[*Package]*Package               // imports redirected to private runtime archives
	dead        map[*Package]bool                   // named imports seen only in unused bodies
	init        bool                                // a possible initialization effect
	runtimeInit bool                                // a transitive runtime edge to verify in the archive
}

// The driver can rule out executable code for literal expressions
// without resolving names or types. A package-level function literal
// contributes a function value, not a call to the body. Never assume
// an identifier denotes a constant, even for a predeclared name.
// The compiler independently checks the actual init task.
func ownershipStaticValue(x ast.Expr) bool {
	switch x := ast.Unparen(x).(type) {
	case *ast.BasicLit, *ast.FuncLit:
		return true
	case *ast.CompositeLit:
		// An array or slice literal has constant indices, even when
		// written as names. Check each value independently. A map
		// literal, in contrast, can execute arbitrary key expressions.
		if _, ok := x.Type.(*ast.ArrayType); !ok {
			return false
		}
		for _, v := range x.Elts {
			if kv, ok := v.(*ast.KeyValueExpr); ok {
				v = kv.Value
			}
			if !ownershipStaticValue(v) {
				return false
			}
		}
		return true
	case *ast.UnaryExpr:
		switch x.Op {
		case token.ADD, token.SUB, token.XOR, token.NOT:
			return ownershipStaticValue(x.X)
		}
	case *ast.BinaryExpr:
		return ownershipStaticValue(x.X) && ownershipStaticValue(x.Y)
	}
	return false
}

func ownershipHasInit(f *ast.File) bool {
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil && d.Name.Name == "init" {
				return true
			}
		case *ast.GenDecl:
			if d.Tok == token.VAR {
				for _, spec := range d.Specs {
					for _, x := range spec.(*ast.ValueSpec).Values {
						if !ownershipStaticValue(x) {
							return true
						}
					}
				}
			}
		}
	}
	return false
}

// ownershipTypeOnly separates the packages needed to type-check source from
// those required by executable code. Keep a single checked archive whenever
// any live importer needs it. Do this after template dispatch converges.
func ownershipTypeOnly(all []*Package, checked, explicit map[*Package]bool, imports map[*Package]*ownershipImports) {
	// PackageList visits dependencies first. Unknown or implicit dependencies
	// may have effects even when none of their names are used.
	for _, p := range all {
		e := imports[p]
		if !checked[p] || p.Internal.InheritFlags || len(p.GoFiles) == 0 || p.Error != nil {
			e.init = true
		}
		for _, dep := range p.Internal.Imports {
			// Checked code uses the native ABI archive for type information.
			// Its unverified implementation does not by itself make a dead
			// importer live. The compiler still verifies the actual init
			// task before removing either the ABI or a type-only import.
			if dep.Standard && dep.ImportPath == "internal/abi" && !checked[dep] {
				continue
			}
			if p.Standard && dep.Standard && dep.ImportPath == "runtime" {
				e.runtimeInit = true
				continue
			}
			if imports[dep].runtimeInit {
				e.runtimeInit = true
			}
			if dep.ImportPath != "unsafe" && imports[dep].init {
				e.init = true
			}
		}
	}
	// Visit importers first. A package reachable only through a deleted
	// edge still needs its dependencies to type-check the original source.
	live := maps.Clone(explicit)
	for _, p := range slices.Backward(all) {
		if !checked[p] {
			continue
		}
		// A selected source set can declare operations supplied by the
		// ownership compiler. It cannot be compiled as an ordinary
		// archive, even below a type-only edge. Its dependencies still
		// participate in the same traversal.
		if !live[p] && !(p.Standard && ownershipSources(p.ImportPath) != nil) {
			// The compiler checks the actual init task after static
			// initialization. This request alone cannot remove a task.
			if imports[p].runtimeInit {
				p.Internal.OwnershipRoots = "ownershipmetadata\n"
			}
			delete(checked, p)
			continue
		}
		for _, dep := range p.Internal.Imports {
			if !imports[p].dead[dep] || imports[dep].init {
				live[dep] = true
			}
		}
	}
}
