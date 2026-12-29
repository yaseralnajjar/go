// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package load

import (
	"slices"
	"testing"

	"cmd/internal/objabi"
)

func TestOwnershipBootstrap(t *testing.T) {
	for _, tc := range []struct {
		name    string
		disable func(*Package)
	}{
		{"shared", nil},
		{"assembly", func(p *Package) { p.SFiles = []string{"asm.s"} }},
		{"ordinary", func(p *Package) { p.Standard = false }},
		{"inherited", func(p *Package) { p.Internal.InheritFlags = true }},
		{"alias", func(p *Package) { p.GoFiles = append(p.GoFiles, "alias.go") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newPkg := ownershipTestFile(t)
			unsafe := newPkg("unsafe", "")
			unsafe.ImportPath = "unsafe"
			lib := newPkg("stringslite", `import _ "unsafe"
func Read(){}
func Write(){}`, unsafe)
			lib.Standard, lib.ImportPath = true, "internal/stringslite"
			newPkg("alias", "//go:linkname Write runtime.write")
			if tc.disable != nil {
				tc.disable(lib)
			}
			rt := newPkg("runtime", `import "internal/stringslite"
func f(){stringslite.Write()}`, lib)
			rt.Standard, rt.ImportPath = true, "runtime"
			app := newPkg("main", `import "internal/stringslite"
func main(){stringslite.Read()}`, lib)
			app.Internal.RawImports[0], rt.Internal.RawImports[0] = lib.ImportPath, lib.ImportPath
			app.Internal.Imports = append(app.Internal.Imports, rt)
			checked := map[*Package]bool{app: true, lib: true}
			ownershipRoots([]*Package{app}, checked)
			if rt.Internal.Imports[0] != lib || app.Internal.Imports[0] != lib || len(app.Internal.BootstrapImports) != 0 {
				t.Fatal("source graph changed")
			}
			imports := rt.Internal.BootstrapImports
			if tc.disable != nil {
				if imports != nil || rt.Internal.OwnershipRoots != "" || lib.Internal.OwnershipRoots != "ownershiproots Read Write\n" {
					t.Fatalf("lost shared archive: %v %q %q", imports != nil, rt.Internal.OwnershipRoots, lib.Internal.OwnershipRoots)
				}
				return
			}
			if len(imports) != 1 {
				t.Fatal("expected one private import")
			}
			alt := imports[0]
			if alt == nil || alt.ImportPath != objabi.OwnershipBootstrapPrefix+lib.ImportPath || checked[alt] ||
				!slices.Contains(alt.Internal.Gcflags, "-l=1") || len(lib.Internal.Gcflags) != 0 {
				t.Fatal("runtime did not get a separate non-inlining archive")
			}
			if got, want := rt.Internal.OwnershipRoots, "importmap "+lib.ImportPath+"="+alt.ImportPath+"\n"; got != want {
				t.Errorf("runtime roots = %q, want %q", got, want)
			}
			if got, want := lib.Internal.OwnershipRoots, "ownershiproots Read\n"; got != want {
				t.Errorf("application roots = %q, want %q", got, want)
			}
		})
	}
}
