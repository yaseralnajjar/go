// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestArgumentFaultRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func show(i int){if i==42{println("pass")}}
func run(i int){
 p:=leaf.New(42)
 defer func(){if recover()!=nil{println("pass")}}()
 show(p[0]/i)
}
func main(){run(0);run(1)}`)
	checkProfiles(t, dir, "pass\npass\n")
	checkUnwindTrace(t, dir, "1 write -1 2 -2 write")
}

// A failed bound skips the call but must still release the live page.
func TestArgumentOrderRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
//go:noinline
func step(i *int)int{*i++;return *i}
func show(n,v int){if n==1&&v==42{println("pass")}}
func run(i int){
 p:=leaf.New(42)
 a:=make([]int,1)
 defer func(){if recover()!=nil{println("pass")}}()
 show(len(a[:step(&i)]),p[0])
}
func main(){run(1);run(0)}`)
	checkProfiles(t, dir, "pass\npass\n")
	checkUnwindTrace(t, dir, "1 write -1 2 write -2")
}
