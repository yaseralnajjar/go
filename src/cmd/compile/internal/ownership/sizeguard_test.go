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

func TestSliceExtension(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func test(n int) {
 defer func(){if recover()!=nil {println("bad size")}}()
 var p []int
 p=append(p,42,43,44)
 p=p[:1]
 p=append(p,make([]int,n)...)
 println(len(p),cap(p))
 for i,v:=range p{if i==0 && v!=42 || i!=0 && v!=0 {println("bad data",i,v)}}
}
func main(){test(0);test(1);test(2);test(10);test(80000);test(-1);test(1<<62)}`)
	checkProfiles(t, dir, "1 3\n2 3\n3 3\n11 12\n80001 80896\nbad size\nbad size\n")
}

func TestSliceExtensionCount(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func count(n int)int{println("count",n);return n}
func extend(n int){
 defer func(){if recover()!=nil{println("caught")}}()
 var b []byte
 b=append(b,make([]byte,count(n))...)
 b=append(b,make([]byte,len(b))...)
 println(len(b))
}
func main(){
 extend(7);extend(-1)
 var a []int
 a=append(a,make([]int,0)...)
 println(a==nil)
 a=append(a,make([]int,16)...)
 a[15]=42
 println(a[15])
}`)
	checkProfiles(t, dir, "count 7\n14\ncount -1\ncaught\ntrue\n42\n")
}

func TestSliceExtensionImported(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Extend(n int)int {
 var p []int
 p=append(p,2)
 p=append(p,make([]int,n)...)
 return len(p)
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(n int){defer func(){if recover()!=nil{println("caught")}}();println(leaf.Extend(n))}
func main(){run(5);run(-1);run(1<<62)}`)
	checkProfiles(t, dir, "6\ncaught\ncaught\n")
}

func TestSliceExtensionReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"unbounded", "var p []int;p=append(p,make([]int,n)...);println(len(p))"},
		{"extra capacity", "var p []int;p=append(p,make([]int,2,n)...);println(len(p))"},
		{"pointer elements", "var p []*int;p=append(p,make([]*int,1)...);println(len(p))"},
		{"borrowed by range", "p:=[]int{1,2};for range p{p=append(p,make([]int,1)...)};println(len(p))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc test(n int){"+tc.body+"}\nfunc main(){test(2)}")
			rejectProfiles(t, dir)
		})
	}
}

func TestSliceSizeReplacement(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"conditional", `package main
func run(s string,ok bool) {
 var b []byte
 if ok {b=make([]byte,0,len(s)/2)}
 b=append(b,42)
 println(len(b),b[0])
}
func main(){run("abcd",true);run("abcd",false)}
`, "1 42\n1 42\n"},
		{"recover", `package main
func step(n int)int{print("step/");return n}
func run(n int){
 defer func(){if recover()!=nil{println("caught")}}()
 b:=make([]int,9000)
 b[0]=3
 if n!=0{b=make([]int,n-1,step(n+1))}
 println(len(b))
}
func main(){run(0);run(4);run(-2)}
`, "9000\nstep/3\nstep/caught\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", tc.src)
			checkProfiles(t, dir, tc.want)
		})
	}
}
