// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// Check the caller's map after recovery, as well as the order of
// reclamation relative to the writes on each path.
func TestBorrowedMapTemporaryKeyUnwind(t *testing.T) {
	d := setup(t)
	write(t, d, "leaf/leaf.go", relayLibrary)
	program := func(body string) {
		write(t, d, "main.go", `package main
import "example.org/check/leaf"
func use(m map[*leaf.Page]int, fail bool){
 p:=leaf.New(42)
 m[p]=p[0]
 if m[p]==42 {println("pass")}
 `+body+`
}
func run(m map[*leaf.Page]int){
 defer func(){if recover()!=nil{println("pass")}}()
 use(m,false)
 use(m,true)
 println("wrong")
}
func main(){m:=make(map[*leaf.Page]int);run(m);if len(m)!=0{println("stale")}}
`)
	}
	program("delete(m,p);if fail{panic(1)}")
	compareOutputs(t, d, "pass\npass\npass\n")
	checkUnwindTrace(t, d, "1 write -1 2 write -2 write")
	program("if fail{panic(1)};delete(m,p)")
	rejectProfilesWith(t, d, "must outlive its map")
}
