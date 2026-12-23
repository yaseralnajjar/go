// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package load

import (
	"bytes"
	"slices"

	"cmd/internal/objabi"
)

type bootstrapPlan map[*Package]map[*Package]*Package

// A runtime dependency can also be an application import. Runtime
// compilation needs complete bodies and escape summaries even for code
// unreachable from the ownership entry point. A private compile-time
// archive keeps those uses out of the application's set of roots.
//
// Keep the normal package identity on every checked edge. Only implicit
// runtime imports can use a private identity. Suppress inline exports
// and let the linker reject any surviving reference to the archive.
func ownershipBootstrap(all []*Package, checked, explicit map[*Package]bool) (bootstrapPlan, []*Package) {
	paths := make(map[string]bool)
	for _, p := range all {
		paths[p.ImportPath] = true
	}
	edges := make(bootstrapPlan)
	copies := make(map[*Package]*Package)
	var variants []*Package
	for _, p := range all {
		if checked[p] || !p.Standard || !objabi.LookupPkgSpecial(p.ImportPath).Runtime {
			continue
		}
		for i, dep := range p.Internal.Imports {
			if !checked[dep] || explicit[dep] || i >= len(p.Internal.RawImports) || p.Internal.RawImports[i] != dep.ImportPath {
				continue
			}
			alt, seen := copies[dep]
			if !seen {
				path := objabi.OwnershipBootstrapPrefix + dep.ImportPath
				if !paths[path] && canSplitBootstrap(dep) {
					v := *dep
					v.ImportPath = path
					v.Target = ""
					// The synthetic path no longer identifies this as
					// a runtime package to the compiler. Keep the
					// runtime checks and disable inlining explicitly.
					v.Internal.Gcflags = append(slices.Clip(dep.Internal.Gcflags), "-+", "-l=1")
					alt = &v
					variants = append(variants, alt)
				}
				copies[dep] = alt
			}
			if alt != nil {
				if edges[p] == nil {
					edges[p] = make(map[*Package]*Package)
				}
				edges[p][dep] = alt
			}
		}
	}
	return edges, variants
}

// Assembly and linkname can refer to a package outside the Go import
// graph. Packages with compiler-supplied operations require checked
// compilation. Preserve a single archive in each of these cases.
func canSplitBootstrap(p *Package) bool {
	if !p.Standard || !objabi.LookupPkgSpecial(p.ImportPath).Runtime || ownershipSources(p.ImportPath) != nil ||
		p.Error != nil || p.Internal.InheritFlags || p.Internal.Ownership || len(p.GoFiles) == 0 ||
		len(p.SFiles)+len(p.CgoFiles)+len(p.SysoFiles) != 0 || !slices.Contains(p.Internal.RawImports, "unsafe") {
		return false
	}
	for _, file := range p.mkAbs(slices.Clone(p.GoFiles)) {
		src, err := ownershipSource(p, file)
		if err != nil || bytes.Contains(src, []byte("//go:linkname")) {
			return false
		}
	}
	return true
}

// Install private edges only after root analysis succeeds. A dependency
// used solely for type checking already has a full archive. Keep the
// original imports for go list, diagnostics and subsequent build graphs.
func (plan bootstrapPlan) apply(checked map[*Package]bool) {
	for p, redirects := range plan {
		for i, dep := range p.Internal.Imports {
			alt := redirects[dep]
			if alt == nil || !checked[dep] {
				continue
			}
			if p.Internal.BootstrapImports == nil {
				p.Internal.BootstrapImports = slices.Clone(p.Internal.Imports)
			}
			p.Internal.BootstrapImports[i] = alt
			p.Internal.OwnershipRoots += "importmap " + dep.ImportPath + "=" + alt.ImportPath + "\n"
		}
	}
}
