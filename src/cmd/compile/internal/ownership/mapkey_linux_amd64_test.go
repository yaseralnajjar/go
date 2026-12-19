// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// A table is discarded on both the normal and exceptional return.
// Neither path owns its keys. Both pages must remain accessible to
// the deferred readers until their caller finishes recovery.
func TestBorrowedMapKeyLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func printPage(p *leaf.Page){if p[0]==42{println("pass")}}
func read(p,q *leaf.Page,fail bool){
 defer printPage(q)
 m:=map[*leaf.Page]int{p:10,q:20}
 if m[p]+m[q]==30{println("pass")}
 if fail{panic(1)}
}
func main(){
 p:=leaf.New(42)
 q:=leaf.New(42)
 defer printPage(p)
 defer func(){if recover()!=nil{println("pass")}}()
 read(p,q,false)
 read(p,q,true)
 println("wrong")
}
`)
	compareOutputs(t, dir, "pass\npass\npass\npass\npass\npass\n")
	checkUnwindTrace(t, dir, "1 2 write write write write write write -2 -1")
}

// A deferred reader must finish before the table is discarded on
// either exit. The caller's pages outlive both helper frames.
func TestBorrowedMapKeyDeferred(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "reader/reader.go", `package reader
import "example.org/check/leaf"
func Check(m map[*leaf.Page]int,p *leaf.Page){
 if m[p]==42 && p[0]==42{println("pass")}
}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
import "example.org/check/reader"
func read(p,q *leaf.Page,fail bool){
 m:=map[*leaf.Page]int{p:40,q:2}
 defer reader.Check(m,p)
 m[p]+=m[q]
 if fail{panic(1)}
}
func main(){
 p:=leaf.New(42)
 q:=leaf.New(42)
 defer func(){if recover()!=nil{println("pass")}}()
 read(p,q,false)
 read(p,q,true)
 println("wrong")
}
`)
	compareOutputs(t, dir, "pass\npass\npass\n")
	checkUnwindTrace(t, dir, "1 2 write write write -2 -1")
}
