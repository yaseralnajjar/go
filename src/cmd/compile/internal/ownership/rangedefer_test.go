// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

// Check every mask bit against Go's LIFO semantics. Negative bounds
// and a partial final iteration must leave unused slots untouched.
func TestRangeDeferCapacity(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func digit(i int){
 switch i%4{case 0:print("0");case 1:print("1");case 2:print("2");case 3:print("3")}
}
func run(n,stop int){
 defer println(".")
 count:=min(n,64)
 for i:=range count{
  if i==stop{return}
  if i%3==1{continue}
  defer digit(i)
  if i==63{defer print("*")}
  i=0
 }
}
func main(){
 for n:=range 69{run(n-2,-1)}
 run(64,33)
}`)
	var want strings.Builder
	add := func(n int) {
		for i := min(n, 64) - 1; i >= 0; i-- {
			if i == 63 {
				want.WriteByte('*')
			}
			if i%3 != 1 {
				want.WriteByte('0' + byte(i%4))
			}
		}
		want.WriteString(".\n")
	}
	for n := range 69 {
		add(n - 2)
	}
	add(33)
	checkProfiles(t, dir, want.String())
}

func TestRangeDeferInputs(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func show(v int){if v%2==0{print("a")}else{print("b")}}
func run(n int){
 a:=[3]int{1,2,4}
 b:=[]int{4,5,6,7}
 for _,v:=range a{defer show(v)}
 for _,v:=range b{defer show(v)}
 for range n&15{defer print(".")}
 a[0]=0
 b[1]=0
}
func main(){run(19);println("!")}`)
	checkProfiles(t, dir, "...babaaab!\n")
}

func TestRangeDeferUnwind(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func show(i int){
 if i==10{print("x");panic(2)}
 if i==8{print("y");panic(1)}
 print(".")
}
func run(n int){
 defer func(){if recover()!=nil{println("!")}}()
 for i:=range min(16,n){
  defer show(i)
  if i==11{panic(3)}
 }
}
func main(){run(16);run(0)}`)
	checkProfiles(t, dir, ".x.y........!\n")
}

func TestRangeDeferGuards(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func mark(i int){if i%2==0{print("a")}else{print("b")}}
func guarded(n int) {
 if n>64{return}
 for i:=range n {defer mark(i)}
 println(".")
}
func arm(n uint8){
 if n<9 {
  for range n {defer print("x")}
 }
}
func unwind(n int){
 if 4<n{return}
 defer func(){if recover()!=nil{println("!")}}()
 for i:=range n {
  defer mark(i)
  if i==2{panic(1)}
 }
}
func main(){
 guarded(-2);guarded(0);guarded(3);guarded(64);guarded(65)
 arm(8);arm(9);arm(255)
 unwind(4);unwind(5)
}`)
	checkProfiles(t, dir, ".\n.\n.\naba.\n"+strings.Repeat("ba", 32)+"xxxxxxxxaba!\n")
}

func TestRangeDeferLimitReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"guard too high", "if n>65{return};for range n{defer print(\"x\")}"},
		{"stale guard", "if n>64{return};n++;for range n{defer print(\"x\")}"},
		{"other arm", "if n<=64{return};for range n{defer print(\"x\")}"},
		{"merged guard", "if n<=64{println(n)};for range n{defer print(\"x\")}"},
		{"narrow guard", "if uint8(n)>64{return};for range n{defer print(\"x\")}"},
		{"disjunction", "if n<=64||n==88{for range n{defer print(\"x\")}}"},
		{"mask", "for range n&127{defer println(\"x\")}"},
		{"ceiling", "for range min(n,65){defer println(\"x\")}"},
		{"reassigned", "k:=min(n,8);k=n;for range k{defer println(\"x\")}"},
		{"slice_growth", "a:=[]int{1};a=append(a,2);for range a{defer println(\"x\")}"},
		{"frame", "for i:=range 64{defer pair(i,n)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func pair(i,j int){if i==j{println("match")}}
func run(n int){`+tc.body+`}
func main(){run(70)}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestRangeDeferStackBorrow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", scalarAccess)
	write(t, dir, "main.go", `package main

import "example.org/check/leaf"

type pair struct{ a,b int }
type ref *int

func show(p *int, before int) { println(before,*p) }
func add[T ~int](p,q *T) { *p+=*q }

func run(stop int) {
	var x [3]pair
	p:=&x
	for i:=range 3 {
		if i==stop { return }
		if i==1 { continue }
		x[i]=pair{i,10}
		row:=&p[i]
		var saved ref=&row.a
		defer show((*int)(saved),row.a)
		defer add(&p[i].a,&row.b)
		defer leaf.Add(&x[i].b,1)
		i=1
	}
	x[0].a=31
}

func reused() {
	var i int
	for i=range 3 { defer show(&i,i) }
	i=8
}

func main(){
	run(0)
	run(2)
	run(-1)
	reused()
}`)
	checkProfiles(t, dir, "0 11\n2 13\n0 42\n2 8\n1 8\n0 8\n")
}

func TestRangeDeferStackWorker(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func inc(p *int){ *p++; println(*p) }
func work(done chan int){
	defer close(done)
	x:=1
	p:=&x
	for range 3 { defer inc(p) }
	x=39
}
func main(){
	done:=make(chan int)
	go work(done)
	<-done
}`)
	checkProfiles(t, dir, "40\n41\n42\n")
}

func TestRangeDeferStackReject(t *testing.T) {
	const local = "storage declared outside the loop"
	for _, tc := range []struct{ name, body, want string }{
		{"iteration key", "for i:=range 2{defer read(&i)}", local},
		{"iteration slot", "for i:=range 2{x:=i;defer read(&x)}", local},
		{"shadow", "x:=1;defer read(&x);for i:=range 2{x:=i;defer read(&x)}", local},
		{"inner array", "for i:=range 2{var x [2]int;p:=&x;defer read(&p[i])}", local},
		{"inner field", "for range 2{var x pair;p:=&x;q:=p;defer read(&q.a)}", local},
		{"inner copy", "for range 2{x:=1;p:=&x;q:=p;defer read(q)}", local},
		{"outer heap", "x:=new(int);for range 2{defer read(x)}", local},
		{"generic overlap", "x:=1;p:=&x;for range 2{defer add(p,&x)}", "overlapping exclusive borrows"},
		{"index overflow", "var x [2]int;for i:=range 3{defer read(&x[i])}", "deferred stack borrow requires a proven array index"},
		{"frame limit", "x,y:=1,2;for range 64{defer add(&x,&y)}", "loop defer storage exceeds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type pair struct{a,b int}
func read(p *int){println(*p)}
func add[T ~int](p,q *T){*p+=*q}
func main(){`+tc.body+`}`)
			rejectProfilesWith(t, dir, tc.want)
		})
	}
}

func TestRangeDeferRecursion(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func again(n int){
	if n>0 {again(n-1); return}
	println("done")
}
func main(){for range 2 {defer again(20)}}`)
	checkProfiles(t, dir, "done\ndone\n")
}
