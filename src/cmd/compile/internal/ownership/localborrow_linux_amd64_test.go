// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"debug/elf"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalScalarBorrowPlacement(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", scalarAccess)
	write(t, dir, "main.go", scalarBorrows)
	for _, flags := range [][]string{{"-ownership", "-gcflags=-m=2"}, {"-ownership", "-gcflags=all=-N -l -m=2"}} {
		out, err := build(t, dir, flags...)
		if err != nil || !strings.Contains(out, "verified local borrow p of x") || !strings.Contains(out, "verified local borrow s of x") {
			t.Fatalf("%v: %v\n%s", flags, err, out)
		}
		app := filepath.Join(dir, "app")
		f, err := elf.Open(app)
		if err != nil {
			t.Fatal(err)
		}
		syms, err := f.Symbols()
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		for _, sym := range syms {
			switch sym.Name {
			case "runtime.ownershipAlloc", "runtime.ownershipFree", "runtime.mallocgc", "runtime.gcStart":
				t.Errorf("stack-only program contains %s", sym.Name)
			}
		}
		checkOwnershipMappingTrace(t, app, "write")
	}
}
