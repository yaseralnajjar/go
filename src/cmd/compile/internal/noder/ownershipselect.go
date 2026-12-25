// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

import (
	"slices"
	"strconv"

	"cmd/compile/internal/base"
	"cmd/compile/internal/syntax"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/compile/internal/types2"
	"cmd/internal/goobj"
)

// A closed dependency can contain generic functions
// whose bodies would carry unsupported imports into an importer. Select
// declarations after type checking, before serializing any generic body.
// Keep the complete method set, types, variables, constants, init functions
// and all references from retained code. An unused concrete method may lose
// its body, never its signature.
func (pw *pkgWriter) selectOwnershipDecls(noders []*noder, roots map[string]bool) map[string]bool {
	if roots == nil || pw.curpkg.Name() == "main" {
		return nil
	}
	// The compiler inserts these guard calls in importers after
	// source dependency selection, including through type aliases.
	if base.Flag.Std && (pw.curpkg.Path() == "sync/atomic" || pw.curpkg.Path() == "sync" && (roots[".Do"] || roots["Once.Do"] || roots["OnceFunc"])) {
		roots[".Lock"], roots[".Unlock"] = true, true
	}
	// Cancellation scopes take and compare timestamps in the importing
	// function. Their clock calls have no explicit source selector.
	if base.Flag.Std && pw.curpkg.Path() == "time" {
		roots[".deadline"], roots[".timerTick"], roots[".Before"] = true, true, true
	}
	remove := make(map[string]bool)
	for _, imp := range pw.curpkg.Imports() {
		switch imp.Path() {
		case "unsafe":
			remove[imp.Path()] = true
		case "runtime", "internal/race":
			if base.Flag.Std {
				remove[imp.Path()] = true
			}
		}
	}
	// The driver predicts which imports occur only in dead bodies.
	// Recheck both parts here. An imported init task also represents
	// initializers of its transitive dependencies (see pkginit.MakeTask).
	typeOnly := base.Flag.Cfg.OwnershipTypeOnly
	for _, imp := range typecheck.Target.Imports {
		if typeOnly[imp.Path] {
			remove[imp.Path] = true
		}
	}
	if len(remove) == 0 {
		return nil
	}

	// Check every use before constant folding. Do not infer anything
	// about an import's effects from the absence of a selector alone.
	seen := make(map[*types2.Func]bool)
	var work []*types2.Func
	add := func(fn *types2.Func) {
		fn = fn.Origin()
		if !seen[fn] && pw.funDecls[fn] != nil {
			seen[fn] = true
			work = append(work, fn)
		}
	}
	// A concrete selection already identifies the declaring method,
	// including through embedding. For an interface selection, index
	// possible local implementations by name and check the signature
	// at the use. Other signatures may be needed by later selections.
	methods := make(map[string][]*types2.Func)
	queried := make(map[*types2.Func]bool)
	for fn, decl := range pw.funDecls {
		if decl.Recv != nil {
			methods[fn.Name()] = append(methods[fn.Name()], fn)
		}
	}
	visit := func(decl syntax.Decl) {
		// A signature in generic code may still contain free type
		// parameters. Keep all candidates until instantiation in IR.
		concrete := false
		if d, ok := decl.(*syntax.FuncDecl); ok {
			if fn, ok := pw.info.Defs[d.Name].(*types2.Func); ok {
				sig := fn.Signature()
				concrete = sig.TypeParams().Len() == 0 && sig.RecvTypeParams().Len() == 0
			}
		}
		syntax.Inspect(decl, func(n syntax.Node) bool {
			if x, ok := n.(*syntax.Name); ok {
				obj := pw.info.Uses[x]
				if obj != nil && obj.Pkg() != nil {
					delete(remove, obj.Pkg().Path())
				}
				switch obj := obj.(type) {
				case *types2.Func:
					if recv := obj.Signature().Recv(); recv != nil && types2.IsInterface(recv.Type()) && (!concrete || !queried[obj]) {
						queried[obj] = true
						name := obj.Name()
						methods[name] = slices.DeleteFunc(methods[name], func(method *types2.Func) bool {
							sig := method.Signature()
							if concrete && sig.RecvTypeParams().Len() == 0 && !types2.Identical(sig, obj.Signature()) {
								return false
							}
							add(method)
							return true
						})
					}
					if obj.Pkg() == pw.curpkg {
						add(obj)
					}
				case *types2.PkgName:
					delete(remove, obj.Imported().Path())
				}
			}
			return true
		})
	}
	for _, p := range noders {
		for _, decl := range p.file.DeclList {
			switch d := decl.(type) {
			case *syntax.ImportDecl:
				if id := d.LocalPkgName; id != nil && (id.Value == "_" || id.Value == ".") {
					path := ownershipImportPath(d)
					// A blank unsafe import in the standard library
					// may exist only to declare external functions.
					// Check all their references below, including
					// references from instantiated generic bodies.
					if path == "unsafe" && id.Value == "_" && base.Flag.Std && len(pw.linknames) != 0 {
						continue
					}
					delete(remove, path)
				}
			case *syntax.FuncDecl:
				fn, ok := pw.info.Defs[d.Name].(*types2.Func)
				if !ok {
					visit(d)
					continue
				}
				link, linked := pw.linknames[fn]
				// Only an unreferenced, private standard library
				// declaration can lose its link to a runtime symbol.
				external := linked && base.Flag.Std && !fn.Exported() && d.Body == nil &&
					(link.std || link.remote == pw.curpkg.Path()+"."+fn.Name())
				key := fn.Name()
				if d.Recv != nil {
					key = "." + key
				}
				keep := base.Flag.Cfg.OwnershipSignatures[key]
				if d.Recv != nil || keep {
					// Retain all signature dependencies. A caller can need
					// the type even when it emits no call to this body.
					sig := *d
					sig.Body = nil
					visit(&sig)
				}
				// The ownership pass needs concrete Error bodies to
				// validate constructors returning the built-in error.
				sig := fn.Signature()
				requested := roots[key]
				if d.Recv != nil && !requested {
					requested = roots[recvBase(sig.Recv()).Obj().Name()+key]
				}
				if key == "init" || requested || key == ".Error" ||
					(d.Recv != nil || keep) && (sig.RecvTypeParams().Len() != 0 || sig.TypeParams().Len() != 0) ||
					!external && (linked || d.Body == nil || asPragmaFlag(d.Pragma) != 0) {
					add(fn)
				}
			default:
				visit(decl)
			}
		}
	}
	for len(work) > 0 {
		fn := work[len(work)-1]
		work = work[:len(work)-1]
		visit(pw.funDecls[fn])
	}
	for obj := range pw.linknames {
		fn, ok := obj.(*types2.Func)
		if !ok || seen[fn] {
			delete(remove, "unsafe")
			break
		}
	}
	for _, imp := range typecheck.Target.Imports {
		if !typeOnly[imp.Path] {
			continue
		}
		if !remove[imp.Path] {
			base.Errorf("ownership: type-only import %q is required by a retained declaration", imp.Path)
		} else if imp.Lookup(".inittask").Def != nil && !imp.RuntimeOnlyInit {
			base.Errorf("ownership: type-only import %q requires initialization", imp.Path)
			delete(remove, imp.Path)
		}
	}
	if len(remove) == 0 {
		return nil
	}
	omitted := make(map[string]bool)
	for fn := range pw.funDecls {
		if !seen[fn] {
			if decl := pw.funDecls[fn]; decl.Recv != nil || base.Flag.Cfg.OwnershipSignatures[fn.Name()] {
				if pw.omittedBodies == nil {
					pw.omittedBodies = make(map[*types2.Func]bool)
				}
				pw.omittedBodies[fn] = true
				continue
			}
			omitted[fn.Name()] = true
			delete(pw.funDecls, fn)
			delete(pw.linknames, fn)
		}
	}
	for _, p := range noders {
		p.file.DeclList = slices.DeleteFunc(p.file.DeclList, func(decl syntax.Decl) bool {
			switch d := decl.(type) {
			case *syntax.ImportDecl:
				path := ownershipImportPath(d)
				return remove[path]
			case *syntax.FuncDecl:
				return d.Recv == nil && omitted[d.Name.Value]
			}
			return false
		})
	}
	// unsafe has no initializer. runtime and internal/race are already
	// dependencies of the bootstrap runtime. They must supply neither
	// data nor calls to the checked package. All other removed imports
	// have no use in a retained declaration and no initialization
	// beyond the bootstrap runtime itself.
	pw.curpkg.SetImports(slices.DeleteFunc(pw.curpkg.Imports(), func(p *types2.Package) bool { return remove[p.Path()] }))
	typecheck.Target.Imports = slices.DeleteFunc(typecheck.Target.Imports, func(p *types.Pkg) bool { return remove[p.Path] })
	base.Ctxt.Imports = slices.DeleteFunc(base.Ctxt.Imports, func(p goobj.ImportedPkg) bool { return remove[p.Pkg] })
	return omitted
}

// The import configuration and export data use canonical package paths.
func ownershipImportPath(d *syntax.ImportDecl) string {
	path, _ := strconv.Unquote(d.Path.Value)
	if mapped, ok := base.Flag.Cfg.ImportMap[path]; ok {
		return mapped
	}
	return path
}
