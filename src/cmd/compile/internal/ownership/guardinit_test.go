// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// The only reads of the old values occur in the guards preceding the
// assignments. Dead-local elimination must visit those edges even when
// no use of the newly assigned value survives.
func TestGuardReadsOldValue(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func at(i int){
	v:=42
	defer func(){if recover()!=nil && v==42 {println("index")}}()
	var a [2]int
	v=a[i]
}
//go:noinline
func divide(x, y int){
	old:=x+2
	defer func(){if recover()!=nil && old==42 {println("division")}}()
	old=x/y
}
//go:noinline
func store(i int){
	v:=42
	var a [2]int
	defer func(){if recover()!=nil && v==42 {println("store")}}()
	a[i]=1
	v=23
}
func main(){
	at(0); at(-1); at(2)
	divide(40,2); divide(40,0)
	store(0); store(2)
}`)
	checkProfiles(t, dir, "index\nindex\ndivision\nstore\n")
}
