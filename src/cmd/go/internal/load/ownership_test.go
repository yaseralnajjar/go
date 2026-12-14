// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package load

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOwnershipRoots(t *testing.T) {
	dir := t.TempDir()
	data := map[string]string{
		"a.go": `package main
import x "lib"
import _ "boot"
func main(){x.Z();x.A()}`,
		"b.go": `package main
import x "other"
import "lib"
func b(){x.Z();alt.B()}`,
		"c.go": `package main
func h(obj interface{Read()}){obj.Read()}`,
	}
	for name, src := range data {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0666); err != nil {
			t.Fatal(err)
		}
	}
	var app, lib, other, boot Package
	app.Dir, app.Name, app.GoFiles = dir, "main", []string{"b.go", "a.go", "c.go"}
	lib.Name, other.Name, boot.Name = "alt", "other", "boot"
	app.Internal.RawImports = []string{"boot", "lib", "other"}
	app.Internal.Imports = []*Package{&boot, &lib, &other}
	checked := map[*Package]bool{&app: true, &lib: true, &other: true, &boot: true}

	// A requested library or an incomplete source set needs complete archives.
	ownershipRoots([]*Package{&app, &other}, checked)
	if lib.Internal.OwnershipRoots != "" {
		t.Fatal("partial archive for a library build")
	}
	app.GoFiles = append(app.GoFiles, "missing.go")
	ownershipRoots([]*Package{&app}, checked)
	if lib.Internal.OwnershipRoots != "" {
		t.Fatal("partial archive despite unreadable source")
	}
	app.GoFiles = app.GoFiles[:3]
	ownershipRoots([]*Package{&app}, checked)
	for p, want := range map[*Package]string{
		&app:   "",
		&lib:   "ownershiproots .A .B .Read .Z A B Z\n",
		&other: "ownershiproots .A .B .Read .Z Z\n",
		&boot:  "ownershiproots .A .B .Read .Z\n",
	} {
		if got := p.Internal.OwnershipRoots; got != want {
			t.Errorf("%s roots = %q, want %q", p.Name, got, want)
		}
	}
}

func TestOwnershipSharedRoots(t *testing.T) {
	dir := t.TempDir()
	for name, src := range map[string]string{
		"app.go": `package main; import "bits"; func main(){bits.Read()}`,
		"rt.go":  `package runtime; import b "bits"; func f(){b.Write()}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0666); err != nil {
			t.Fatal(err)
		}
	}
	var app, rt, lib Package
	app.Dir, app.Name, app.GoFiles = dir, "main", []string{"app.go"}
	rt.Dir, rt.Name, rt.GoFiles = dir, "runtime", []string{"rt.go"}
	lib.Name = "bits"
	app.Internal.RawImports = []string{"bits"}
	app.Internal.Imports = []*Package{&lib, &rt}
	rt.Internal.RawImports = []string{"bits"}
	rt.Internal.Imports = []*Package{&lib}
	ownershipRoots([]*Package{&app}, map[*Package]bool{&app: true, &lib: true})
	if got, want := lib.Internal.OwnershipRoots, "ownershiproots .Read .Write Read Write\n"; got != want || rt.Internal.OwnershipRoots != "" {
		t.Fatalf("shared roots = %q, want %q, runtime roots = %q", got, want, rt.Internal.OwnershipRoots)
	}
}
