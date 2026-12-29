// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package load

import (
	"go/parser"
	"go/token"
	"maps"
	"testing"
)

func TestOwnershipImport(t *testing.T) {
	for _, path := range []string{"bytealg", "stringslite"} {
		native := "internal/" + path
		checked := "internal/byteview/" + path
		for _, parent := range []string{"runtime", "internal/stringslite", "internal/runtime/cgroup"} {
			if got := ownershipImport(parent, native); got != native {
				t.Errorf("%s imported %s instead of %s", parent, got, native)
			}
		}
		for _, parent := range []string{"path", "net/netip", "reflect", "fmt"} {
			if got := ownershipImport(parent, native); got != checked {
				t.Errorf("%s imported %s instead of %s", parent, got, checked)
			}
		}
	}
	for _, path := range []string{"internal/cpu", "internal/abi", "internal/bytealg/extra"} {
		if got := ownershipImport("net", path); got != path {
			t.Errorf("unexpected redirect from %s to %s", path, got)
		}
	}
}

// A type-only path can lead to a package with compiler-provided
// operations. Preserve the checked archive and its live dependencies
// without treating it as a package initializer.
func TestOwnershipSourceContract(t *testing.T) {
	for _, path := range []string{"sync/atomic", "context", "time", "os", "strings", "unicode/utf8"} {
		t.Run(path, func(t *testing.T) {
			var leaf, lib, bridge, app Package
			lib.Standard, lib.ImportPath = true, path
			lib.Internal.Imports = []*Package{&leaf}
			bridge.Internal.Imports = []*Package{&lib}
			app.Internal.Imports = []*Package{&bridge}
			all := []*Package{&leaf, &lib, &bridge, &app}
			checked := make(map[*Package]bool)
			imports := make(map[*Package]*ownershipImports)
			for _, p := range all {
				p.GoFiles = []string{"p.go"}
				checked[p] = true
				imports[p] = new(ownershipImports)
			}
			imports[&app].dead = map[*Package]bool{&bridge: true}
			ownershipTypeOnly(all, checked, map[*Package]bool{&app: true}, imports)
			want := path != "unicode/utf8"
			if checked[&bridge] || checked[&lib] != want || checked[&leaf] != want {
				t.Fatalf("checked bridge=%t lib=%t leaf=%t, want false %t %t", checked[&bridge], checked[&lib], checked[&leaf], want, want)
			}
		})
	}
}

func TestOwnershipHasInit(t *testing.T) {
	for _, tc := range []struct {
		decl string
		want bool
	}{
		{"var x int", false},
		{"var x,y = -(2+3), 1<<4", false},
		{"var f = func(){println(1)}", false},
		{"var f = func()int{return 1}()", true},
		{"var x,y = 3, 1+start()", true},
		{"var table = []string{key: \"name\"}", false},
		{"var table = [...]int{1, 3: -2}", false},
		{"var table = []int{1, start()}", true},
		{"var table = [4]int{key: start()}", true},
		{"var table = map[int]int{start(): 1}", true},
		{"var x = true", true},
		{"var x = <-ch", true},
		{"var x = table[1]", true},
		{"var x = other.X", true},
		{"var x = &T{}", true},
		{"func init(){}", true},
	} {
		file, err := parser.ParseFile(token.NewFileSet(), "p.go", "package p\n"+tc.decl, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		if got := ownershipHasInit(file); got != tc.want {
			t.Errorf("%s: got init=%v, want %v", tc.decl, got, tc.want)
		}
	}
}

// Compare the two ordered passes with a path specification. Follow every
// executable use from each target, plus every path leading to an initializer.
// A detached importer must not force its own callees back into the graph.
func FuzzOwnershipImportGraph(f *testing.F) {
	// An initializer keeps its live callees even on an otherwise unused path.
	f.Add([]byte{0, 0, 1, 0, 0, 2}, byte(4), byte(8))
	f.Add([]byte{0, 0, 0, 0, 1, 0, 2, 1, 0, 2}, byte(0), byte(8))
	f.Add([]byte{0, 0, 0, 0, 1, 0, 2, 1, 0, 2}, byte(1), byte(8))
	f.Add([]byte{0, 0, 0, 0, 1, 0, 2, 1, 0, 2}, byte(0), byte(12))
	f.Fuzz(func(t *testing.T, data []byte, initializers, targets byte) {
		const n = 8
		var pkgs [n]Package
		var all []*Package
		imports := make(map[*Package]*ownershipImports)
		checked := make(map[*Package]bool)
		roots := make(map[*Package]bool)
		for i := range pkgs {
			p := &pkgs[i]
			p.GoFiles = []string{"p.go"}
			all = append(all, p)
			checked[p] = true
			if targets&(1<<i) != 0 || i == n-1 {
				roots[p] = true
			}
			e := &ownershipImports{dead: make(map[*Package]bool), init: initializers&(1<<i) != 0}
			imports[p] = e
			for j := range i {
				if len(data) == 0 {
					break
				}
				kind := data[0] % 3
				data = data[1:]
				if kind != 0 {
					dep := &pkgs[j]
					p.Internal.Imports = append(p.Internal.Imports, dep)
					e.dead[dep] = kind == 2
				}
			}
		}
		// Enumerate paths without sharing computed results across paths.
		want := make(map[*Package]bool)
		var hasInit func(*Package) bool
		hasInit = func(p *Package) bool {
			if imports[p].init {
				return true
			}
			for _, dep := range p.Internal.Imports {
				if hasInit(dep) {
					return true
				}
			}
			return false
		}
		var walk func(*Package)
		walk = func(p *Package) {
			want[p] = true
			for _, dep := range p.Internal.Imports {
				if !imports[p].dead[dep] || hasInit(dep) {
					walk(dep)
				}
			}
		}
		for p := range roots {
			walk(p)
		}
		ownershipTypeOnly(all, checked, roots, imports)
		if !maps.Equal(checked, want) {
			for i, p := range all {
				if checked[p] != want[p] {
					t.Errorf("package %d: checked=%v want %v", i, checked[p], want[p])
				}
			}
		}
	})
}
