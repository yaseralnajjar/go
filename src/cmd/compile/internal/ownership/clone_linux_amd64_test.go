// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"testing"
)

func TestCloneRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Input()[]byte{return make([]byte,65536)}
func Duplicate(s []byte)[]byte{return append([]byte{},s...)}
`)
	write(t, dir, "main.go", `package main
import (
	"example.org/check/leaf"
	"slices"
)
func check()bool{
	x:=leaf.Input()
	if len(x)!=65536{return false}
	x[65535]=7
	a:=slices.Clone(x)
	b:=leaf.Duplicate(a)
	clear(x)
	clear(a)
	if b[65535]!=7{return false}
	for i:=range 2{
		c:=slices.Clone(b)
		if i==0{continue}
		return c[65535]==7
	}
	return false
}
func main(){if check(){println("pass")}}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 3 4 -4 5 -5 -3 -2 -1 write", 65536, 65536, 65536, 65536, 65536)
	}
}

// Use an odd capacity so a release rounded to a size class cannot pass
// for a release of the original capacity. The caller drops its result
// after the two loop iterations have each retired their local buffers.
func TestSizedSliceRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func input()[]byte{return make([]byte,32771)}
func test()bool{
	s:=input()
	if len(s)!=32771{return false}
	s[32770]=11
	for i:=range 2 {
		a:=make([]byte,len(s))
		b:=make([]byte,0,len(s))
		if i==0{continue}
		b=append(b,s...)
		copy(a,b)
		return cap(a)==32771&&cap(b)==32771&&a[32770]==11
	}
	return false
}
func main(){if test(){println("pass")}}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 3 -3 -2 4 5 -5 -4 -1 write", 32771, 32771, 32771, 32771, 32771)
	}
}
