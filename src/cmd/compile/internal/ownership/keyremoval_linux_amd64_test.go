// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// Recovery resumes the caller after both the table and its short-lived
// key have been released. A panic before deletion bypasses the proof.
func TestShortMapKeyUnwind(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	program := func(body string) {
		write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func use(fail bool){
 m:=make(map[*leaf.Page]int)
 p:=leaf.New(42)
 m[p]=p[0]
 if m[p]==42{println("pass")}
 `+body+`
}
func main(){
 defer func(){if recover()!=nil{println("pass")}}()
 use(false)
 use(true)
 println("wrong")
}`)
	}
	program("delete(m,p);if fail{panic(1)}")
	compareOutputs(t, dir, "pass\npass\npass\n")
	checkUnwindTrace(t, dir, "1 write -1 2 write -2 write")
	program("if fail{panic(1)};delete(m,p)")
	rejectProfilesWith(t, dir, "must outlive its map")
}
