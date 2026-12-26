// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

// The first new page is pending while the second factory calls a helper.
// Each defer can still read its own page. The implicit panic releases the
// inner frames and the pending page before recovery observes the originals.
func TestImplicitRollback(t *testing.T) {
	const src = `package main
import "example.org/check/leaf"
func check(p *leaf.Page,n int){if p[0]!=n{println("bad")}}
func read(s []int,i int) {
	p:=leaf.New(5)
	defer check(p,5)
	_=s[i]
}
func second(s []int,i int)*leaf.Page {
	p:=leaf.New(4)
	defer check(p,4)
	read(s,i)
	return p
}
func main(){
	p,q:=leaf.New(1),leaf.New(2)
	defer func(){if recover()!=nil && p[0]==1 && q[0]==2 {println("pass")}}()
	s:=make([]int,1)
	p,q=leaf.New(3),second(s,idx)
	if p[0]==3 && q[0]==4 {println("pass")}
}`
	for _, tc := range []struct{ name, index, events string }{
		{"negative", "-1", "1 2 3 4 5 -5 -4 -3 write -2 -1"},
		{"limit", "1", "1 2 3 4 5 -5 -4 -3 write -2 -1"},
		{"success", "0", "1 2 3 4 5 -5 -1 -2 write -4 -3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", strings.Replace(src, "idx", tc.index, 1))
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}

func TestImplicitValueRollback(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
//go:noinline
func first(i int) int {
	p:=leaf.New(3)
	defer func(){if p[0]!=3 {println("bad")}}()
	var a [4]int
	return a[i]
}
func relay(i int) int {
	p:=leaf.New(2)
	defer func(){if p[0]!=2 {println("bad")}}()
	return first(i)
}
func main(){
	p:=leaf.New(1)
	v:=42
	defer func(){if recover()!=nil && v==42 && p[0]==1 {println("pass")}}()
	v=relay(-1)
	println("bad")
}`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "1 2 3 -3 -2 write -1")
}
