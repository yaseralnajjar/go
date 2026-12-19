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
	checkUnwindTrace(t, dir, "1 write -1 2 write -2")
}
