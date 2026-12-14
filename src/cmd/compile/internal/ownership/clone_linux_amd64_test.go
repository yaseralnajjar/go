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
