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

// Every instantiation calls through to the same allocator. Its contract
// must survive re-export, a generic call and a return on either branch.
func TestTransitiveGenericReclamation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/l.go", relayLibrary)
	write(t, dir, "bridge/b.go", `package bridge
import "example.org/check/leaf"
//go:noinline
func New[T ~int](n T)*leaf.Page{return leaf.New(int(n))}
//go:noinline
func Local(n int)*leaf.Page{return New(n)}`)
	write(t, dir, "main.go", `package main
import "example.org/check/bridge"
//go:noinline
func value(n int)int{
 p:=bridge.New(n)
 if n<0{return p[0]}
 q:=bridge.Local(n+1)
 return p[0]+q[0]
}
func main(){if value(-1)+value(21)==42{println("pass")}}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=example.org/check/bridge=-N -l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		t.Run(strings.Join(flags, " "), func(t *testing.T) {
			if out, err := build(t, dir, flags...); err != nil {
				t.Fatalf("build: %v\n%s", err, out)
			}
			checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 -1 2 3 -3 -2 write")
		})
	}
}
