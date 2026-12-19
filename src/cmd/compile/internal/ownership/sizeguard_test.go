// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestSliceSizeGuard(t *testing.T) {
	for _, tc := range []struct{ name, size, want string }{
		{"length", "n", "2 2 false\ncaught\n0 0 false\n1 1 false\ncaught\n"},
		{"both", "n,k", "2 3 false\ncaught\ncaught\ncaught\ncaught\n"},
		{"constant capacity", "n,3", "2 3 false\ncaught\n0 3 false\n1 3 false\ncaught\n"},
		{"constant length", "0,k", "0 3 false\n0 3 false\ncaught\n0 0 false\ncaught\n"},
		{"computed", "n-1", "1 1 false\ncaught\ncaught\n0 0 false\ncaught\n"},
		{"load after call", "n,step(&n)", "step/3 3 false\nstep/0 0 false\nstep/1 1 false\nstep/2 2 false\nstep/caught\n"},
		{"division", "6/n,step(&n)", "step/2 3 false\nstep/caught\nstep/caught\nstep/caught\nstep/caught\n"},
		{"wrapping", "n+1,k+1", "3 4 false\n0 4 false\ncaught\ncaught\ncaught\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
//go:noinline
func step(p *int)int{*p++;print("step/");return *p}
//go:noinline
func run(n,k int){
 defer func(){if recover()!=nil{println("caught")}}()
 a:=make([]int,`+tc.size+`)
 println(len(a),cap(a),a==nil)
}
func main(){
 run(2,3)
 run(-1,3)
 run(0,-1)
 run(1,0)
 run(1<<63-1,1<<63-1)
}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestSliceSizePropagation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func use(n int){
 s:=make([]uint64,n)
 println(len(s))
}
func run(n int){
 defer func(){if recover()!=nil{println("caught")}}()
 use(n)
 println("done")
}
func main(){run(2);run(-1);run(1<<45+1);run(1<<62)}`)
	checkProfiles(t, dir, "2\ndone\ncaught\ncaught\ncaught\n")
}

func TestSliceSizeImported(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Use(n,k int)int{
 a:=make([]int,n,k)
 return len(a)+cap(a)
}
`)
	program := func(handler string) {
		write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(n,k int){
 `+handler+`
 println(leaf.Use(n,k))
}
func main(){run(2,3);run(-1,0);run(2,1);run(1,1<<45+1);run(0,0)}`)
	}
	program(`defer func(){if recover()!=nil{println("caught")}}()`)
	checkProfiles(t, dir, "5\ncaught\ncaught\ncaught\n0\n")
	program("")
	rejectProfiles(t, dir)
}

// A retained caller key cannot outlive its short source, even if the
// only exceptional edge is the size check in another function.
func TestSliceSizeBeforeRemoval(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func use(n int){a:=make([]byte,n);println(len(a))}
func run(m map[*int]int,n int){
 p:=new(int)
 m[p]=1
 use(n)
 delete(m,p)
}
func main(){
 m:=make(map[*int]int)
 defer func(){if recover()!=nil{println("caught")}}()
 run(m,-1)
}`)
	rejectProfilesWith(t, dir, "must outlive its map")
}

// A failing middle argument prevents the remaining calls and the
// outer operation. Calls on either side still run exactly once on
// success. Check the same behavior for a builtin and a direct call.
func TestSliceSizeArgument(t *testing.T) {
	for _, tc := range []struct{ name, call, want string }{
		{"direct", "show(mark(1),count(n),mark(3))", "1/caught\n1/3/1 2 3\n"},
		{"print", `println("sum",mark(1)+count(n)+mark(3))`, "1/caught\n1/3/sum 6\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
//go:noinline
func count(n int)int{b:=make([]byte,n);return len(b)}
//go:noinline
func mark(i int)int{print(i,"/");return i}
func show(x,y,z int){println(x,y,z)}
func run(n int){
 defer func(){if recover()!=nil{println("caught")}}()
 `+tc.call+`
}
func main(){run(-1);run(2)}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}
