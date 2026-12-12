// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"strings"
	"testing"
)

// The stack borrow has no allocation. Keep and At transfer the original
// heap allocation; Clone borrows the same pointer but returns a second owner.
func TestImportedPointerResultLifetimes(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
//go:noinline
func value(n int) int {
	x:=2
	*leaf.Int(&x)=3
	p:=leaf.New(n)
	q:=leaf.At(n,p)
	q=leaf.Keep(q)
	q[0]++
	r:=leaf.Clone(q)
	r[0]+=x
	return q[0]+r[0]
}
func promoted(n int) *leaf.Page {
	p:=new(leaf.Page)
	p[0]=n
	return leaf.Keep(p)
}
func check() int { p:=promoted(9); return p[0] }
func main(){ if value(19)==43 && check()==9 {println("pass")} }`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=example.org/check/leaf=-N -l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		t.Run(strings.Join(flags, " "), func(t *testing.T) {
			if out, err := build(t, dir, flags...); err != nil {
				t.Fatalf("build: %v\n%s", err, out)
			}
			checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 -2 -1 3 -3 write")
		})
	}
}
