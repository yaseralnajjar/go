// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package load

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"cmd/go/internal/cache"
)

type importCache struct {
	cache.Cache
	key cache.ActionID
}

func (c *importCache) Get(id cache.ActionID) (cache.Entry, error) {
	c.key = id
	return c.Cache.Get(id)
}

// Compare repeated loads with newly allocated packages. The same file
// can contribute a direct reference in one build and a possible method
// call in another. An import in one file does not bind a name in another.
func TestOwnershipImplicitCache(t *testing.T) {
	disk, err := cache.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()
	c := &importCache{Cache: disk}
	p := new(Package)
	p.Dir = t.TempDir()
	p.GoFiles = []string{"use.go", "import.go"}
	write := func(file, src string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(p.Dir, file), []byte(src), 0666); err != nil {
			t.Fatal(err)
		}
	}
	write("import.go", `package bridge; import ("a"; l "b"); var v = a.New(); var w = l.Open()`)
	write("use.go", `package bridge; func f(){ v.Read() }`)
	scan := func(name string, shared bool, wantA, wantB string) cache.ActionID {
		t.Helper()
		a, b := new(Package), new(Package)
		a.Name, b.Name = name, "other"
		if shared {
			b = a
		}
		deps := map[string]*Package{"a": a, "b": b}
		uses := map[*Package]map[string]bool{a: {}, b: {}}
		if !implicitOwnershipUses(c, p, deps, uses) {
			t.Fatal("incomplete scan")
		}
		for _, tc := range []struct {
			dep  *Package
			want string
		}{{a, wantA}, {b, wantB}} {
			if got := strings.Join(slices.Sorted(maps.Keys(uses[tc.dep])), " "); got != tc.want {
				t.Fatalf("roots %q, want %q", got, tc.want)
			}
		}
		return c.key
	}
	key := scan("a", false, ".Read New", ".Read Open")
	if scan("a", false, ".Read New", ".Read Open") != key {
		t.Fatal("equivalent import graph changed key")
	}
	if scan("renamed", false, ".New .Read", ".New .Read Open") == key {
		t.Fatal("package rename did not change key")
	}
	scan("a", true, ".Read New Open", ".Read New Open")
	write("use.go", `package bridge; func f(){ v.Seek() }`)
	if scan("a", false, ".Seek New", ".Seek Open") == key {
		t.Fatal("same-size edit did not change key")
	}
	write("import.go", `package bridge; import (. "a"; l "b"); var v = New(); var w = l.Open()`)
	scan("a", false, ".Seek New Open", ".Seek Open")
	write("import.go", `package bridge; import "a"; func broken(`)
	dep := new(Package)
	dep.Name = "a"
	if implicitOwnershipUses(c, p, map[string]*Package{"a": dep}, map[*Package]map[string]bool{dep: {}}) {
		t.Fatal("accepted incomplete input")
	}
}
