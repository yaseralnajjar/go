// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// Reuse the same cache while changing which caller can reach an
// unsupported leaf. All packages still initialize in dependency order.
func TestDependencyBodyRoots(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func init(){println("leaf")}
func Value()int{return 42}
func Bad()int{m:=make(map[float64]int);m[0]=1;return m[0]}
`)
	const bridge = `package bridge
import alias "example.org/check/leaf"
func init(){println("bridge")}
func Read()int{return helper()}
func BadPath()int{return hidden()}
func hidden()int{return alias.Bad()}
`
	write(t, dir, "bridge/bridge.go", bridge)
	write(t, dir, "bridge/other.go", `package bridge
import . "example.org/check/leaf"
func helper()int{return Value()}
`)
	selectRoot := func(name string) {
		write(t, dir, "main.go", `package main
import "example.org/check/bridge"
func main(){if bridge.`+name+`() == 42 {println("pass")}}
`)
	}
	const want = "leaf\nbridge\npass\n"
	selectRoot("Read")
	checkProfiles(t, dir, want)
	selectRoot("BadPath")
	rejectProfilesWith(t, dir, "leaf/leaf.go:")
	selectRoot("Read")
	checkProfiles(t, dir, want)
	for _, decl := range []string{"func init(){hidden()}", "var startup=hidden()", "func init(){f:=hidden;println(f())}"} {
		write(t, dir, "bridge/bridge.go", bridge+decl)
		rejectProfilesWith(t, dir, "leaf/leaf.go:")
	}
}
