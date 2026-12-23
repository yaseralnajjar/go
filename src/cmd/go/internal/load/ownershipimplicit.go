// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package load

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"slices"

	"cmd/go/internal/cache"
)

// An implicit importer such as runtime contributes unconditional roots,
// independent of the application and of which methods are called later.
// Cache just this syntax summary. Checked packages still need the live
// body, template and initialization analyses for the current build graph.
func implicitOwnershipUses(c cache.Cache, p *Package, deps map[string]*Package, uses map[*Package]map[string]bool) bool {
	// Index by raw import path, preserving which paths share a Package.
	// Never retain a package pointer across builds.
	h := cache.NewHash("ownership roots " + p.ImportPath)
	fmt.Fprintf(h, "ownership implicit roots v1 %q\n", p.ImportPath)
	var order []*Package
	indices := make(map[*Package]int)
	for _, path := range slices.Sorted(maps.Keys(deps)) {
		dep := deps[path]
		i, ok := indices[dep]
		if !ok {
			i = len(order)
			indices[dep] = i
			order = append(order, dep)
		}
		fmt.Fprintf(h, "import %q %q %q %d\n", path, dep.ImportPath, dep.Name, i)
	}
	// Use the exact bytes being parsed, including overlays. Keep each
	// file boundary in the key since import scopes are file-local.
	files := p.mkAbs(slices.Clone(p.GoFiles))
	sources := make([][]byte, len(files))
	for i, file := range files {
		src, err := ownershipSource(p, file)
		if err != nil {
			return false
		}
		sources[i] = src
		fmt.Fprintf(h, "file %q %x\n", filepath.Base(file), sha256.Sum256(src))
	}
	id := cache.ActionID(h.Sum())
	if data, _, err := cache.GetBytes(c, id); err == nil {
		var roots [][]string
		if json.Unmarshal(data, &roots) == nil && len(roots) == len(order) {
			for i, names := range roots {
				for _, name := range names {
					uses[order[i]][name] = true
				}
			}
			return true
		}
	}

	methods := make(map[string]bool)
	for i, src := range sources {
		if ownershipMethodUses(files[i], src, deps, methods) {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), files[i], src, parser.SkipObjectResolution)
		if err != nil {
			return false
		}
		ownershipUses(p, f, deps, uses, methods, nil, nil, nil)
	}
	roots := make([][]string, len(order))
	for i, dep := range order {
		maps.Copy(uses[dep], methods)
		roots[i] = slices.Sorted(maps.Keys(uses[dep]))
	}
	// Cache failures never change the set of requested declarations.
	if data, err := json.Marshal(roots); err == nil {
		cache.PutBytes(c, id, data)
	}
	return true
}
