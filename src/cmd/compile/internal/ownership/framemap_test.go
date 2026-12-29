// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// The caller keeps its table through both exits. Only the temporary
// key and the local backing store belong to Run.
func TestFrameMapLoan(t *testing.T) {
	d := setup(t)
	write(t, d, "leaf/leaf.go", `package leaf
func Fresh()*int{return new(int)}
func Save(m map[*int]int,p *int){m[p]++}
`)
	write(t, d, "relay/relay.go", `package relay
import "example.org/check/leaf"
func Run(m map[*int]int,n int)int{
	p:=leaf.Fresh()
	alias:=m
	leaf.Save(alias,p)
	v:=m[p]
	delete(alias,p)
	b:=make([]byte,n)
	return v+len(b)
}
`)
	write(t, d, "main.go", `package main
import "example.org/check/relay"
func run(m map[*int]int,n int){
	defer func(){if recover()!=nil{println("caught")}}()
	println(relay.Run(m,n))
}
func main(){
	q:=new(int)
	m:=map[*int]int{q:17}
	run(m,41)
	run(m,-1)
	run(m,1)
	println(len(m),m[q])
}`)
	checkProfiles(t, d, "42\ncaught\n2\n1 17\n")
}

func TestFrameMapStorage(t *testing.T) {
	d := setup(t)
	write(t, d, "main.go", `package main
func read(m map[int]int,n int)int{
	b:=make([]byte,n)
	return len(b)+m[1]
}
func fill(m map[int]int,n int){
	b:=make([]byte,n)
	m[1]+=len(b)
}
func main(){
	defer func(){if recover()!=nil{println("unexpected panic")}}()
	b:=make([]byte,65537)
	m:=make(map[int]int)
	fill(m,len(b))
	var z map[int]int
	q:=map[int]int(nil)
	println(read(m,1),read(z,2),read(q,3),read(nil,4),m[1])
}`)
	checkProfiles(t, d, "65538 2 3 4 65537\n")
}

func TestFrameMapReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"retained", "m[p]++;b:=make([]byte,n);println(len(b))"},
		{"late", "m[p]++;b:=make([]byte,n);delete(m,p);println(len(b))"},
		{"reinsert", "delete(m,p);b:=make([]byte,n);m[p]=len(b)"},
		{"conditional", "m[p]++;if n>0{delete(m,p)};b:=make([]byte,n);clear(m);println(len(b))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "main.go", `package main
//go:noinline
func fresh()*int{return new(int)}
func use(m map[*int]int,n int){
	p:=fresh()
	`+tc.body+`
}
func main(){
	defer func(){recover()}()
	m:=make(map[*int]int)
	use(m,-1)
}`)
			rejectProfilesWith(t, d, "must outlive its map")
		})
	}
}

func TestFrameMapNilWrite(t *testing.T) {
	d := setup(t)
	write(t, d, "main.go", `package main
func fill(m map[int]int,n int){b:=make([]byte,n);m[1]=len(b)}
func main(){defer func(){recover()}();fill(nil,42)}`)
	rejectProfilesWith(t, d, "overlapping exclusive borrows")
}

// Simple reads stay after the calls, even when one argument needs
// a failure check. A failed call leaves its earlier table writes
// visible to the caller and prevents evaluation of the next call.
func TestFrameMapOrder(t *testing.T) {
	d := setup(t)
	write(t, d, "leaf/leaf.go", `package leaf
func Step(m map[int]int,n int)int{
	m[1]++
	b:=make([]byte,n)
	m[1]+=len(b)
	return m[1]
}`)
	write(t, d, "main.go", `package main
import "example.org/check/leaf"
func attempt(m map[int]int,a,b int){
	defer func(){if recover()!=nil{println("caught")}}()
	println(m[1],leaf.Step(m,a),leaf.Step(m,b),m[1])
}
func run(a,b int){
	m:=map[int]int{1:10}
	attempt(m,a,b)
	println(m[1])
}
func main(){run(1,2);run(-1,2);run(1,-1)}`)
	checkProfiles(t, d, "15 12 15 15\n15\ncaught\n11\ncaught\n13\n")
}

// The direct allocation needs a stable address even when only the
// imported writer inserts the pointer. It must be absent at release.
func TestFrameMapNew(t *testing.T) {
	d := setup(t)
	write(t, d, "leaf/leaf.go", `package leaf
func Store(m map[*int]int,p *int){m[p]++}
`)
	program := func(early, late string) {
		write(t, d, "main.go", `package main
import "example.org/check/leaf"
func use(m map[*int]int,n int){
	p:=new(int)
	leaf.Store(m,p)
	println(m[p])
	`+early+`
	b:=make([]byte,n)
	`+late+`
	println(len(b))
}
func run(m map[*int]int,n int){
	defer func(){if recover()!=nil{println("caught")}}()
	use(m,n)
}
func main(){
	m:=make(map[*int]int)
	run(m,42)
	run(m,-1)
	println(len(m))
}`)
	}
	program("delete(m,p)", "")
	checkProfiles(t, d, "1\n42\n1\ncaught\n0\n")
	program("", "delete(m,p)")
	rejectProfilesWith(t, d, "must outlive its map")
}
