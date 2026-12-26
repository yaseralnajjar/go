// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestLocalAggregateBorrow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
type Pair struct{ A,B int }
func (a *Pair) Sum()int{return a.A+a.B}
func Add(a *Pair,n int){a.B+=n}
func Bump(a *[16]int){a[15]++}
func Read(a,b *Pair)int{return a.A+b.B}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	var x leaf.Pair
	var y [16]int
	p:=&x
	q:=&x
	a:=&y
	p.A=3
	leaf.Add(q,4)
	leaf.Bump(a)
	println(x.A,p.B,q.Sum(),leaf.Read(p,q),y[15])
}`)
	checkProfiles(t, dir, "3 4 7 7 1\n")
}

func TestLocalAggregateBorrowReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"same root", "p:=&x;change(p,&x)"},
		{"aliases", "p:=&x;q:=&x;change(p,q)"},
		{"field", "p:=&x;update(p,&x.b)"},
		{"array", "var a [2]int;q:=&a;both(q,&a[1]);_=x"},
		{"captured slot", "p:=&x;f:=func()int{return x.a};println(f(),p.b)"},
		{"captured pointer", "p:=&x;f:=func()int{return p.b};println(f())"},
		{"retained", "p:=&x;go change(p,p)"},
		{"deferred", "p:=&x;defer update(p,&x.a)"},
		{"over budget", "var a [17]int;p:=&a;println((*p)[0]);_=x"},
		{"pointer field", "var a struct{p *int};p:=&a;println(p.p==nil);_=x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type pair struct{a,b int}
func change(x,y *pair){x.b++;y.b++}
func update(x *pair,y *int){x.b++;*y++}
func both(x *[2]int,y *int){x[1]++;*y++}
func main(){var x pair;`+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestLocalProjection(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"field", "var x struct{v int};p:=&x.v; *p=42;return leaf.Read(p)"},
		{"array", "var x [16]int;p:=&x[9];q:=&x[10];*p=40;*q=2;return leaf.Update(p,q)"},
		{"incremented index", "var x Pair;i:=0;i++;p:=&x.a[i];*p=42;return leaf.Read(p)"},
		{"immutable index", "var a [2]int;i:=1;p:=&a[i];*p=42;return leaf.Read(p)"},
		{"replace", "var x Pair;p:=&x.b;p=&x.a[0];*p++;return leaf.Read(p)+41"},
		{"first", "var a [3]int;p:=&a[0];a[0]=40;return leaf.Add(p,2)"},
		{"nested", "var x [2]Pair; p:=&x[1].a[1];q:=&x[0].a[1];*p=2;*q=40;return leaf.Update(p,q)"},
		{"same read", "var x Pair;p:=&x.b;q:=&x.b;x.b=21;return leaf.Sum(p,q)"},
		{"same later", "var x Pair;p:=&x.b;q:=&x.b;*p=41;*q++;return leaf.Read(p)"},
		{"loop", "var x Pair;for range 21 {p:=&x.a[0];leaf.Add(p,2)};return x.a[0]"},
		{"whole store", "var x Pair;p:=&x.b;*p=1;x=Pair{b:42};return leaf.Read(p)"},
		{"separate argument", "var x Pair;p:=&x.b;x.a[1]=40;*p=2;return leaf.Update(p,&x.a[1])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", scalarAccess)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type Pair struct{ tag byte; a [2]int; b int }
func run()int{`+tc.body+`}
func main(){if run()==42{println("ok")}}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestLocalProjectionReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"same field", "p:=&x.a[1];q:=&x.a[1];add(p,q)"},
		{"direct", "p:=&x.b;add(&x.b,p)"},
		{"overlap", "p:=&x.b;both(p,&x)"},
		{"nested overlap", "p:=&x.a[1];both(p,&x)"},
		{"view", "p:=&x.a[1];write(p,x.a[:])"},
		{"past end", "i:=1;i++;p:=&x.a[i];println(*p)"},
		{"incremented overlap", "i:=0;i++;p:=&x.a[i];add(p,&x.a[1])"},
		{"effect", "p:=&x.a[index()];println(*p)"},
		{"capture", "p:=&x.b;f:=func(){*p++};f()"},
		{"root capture", "p:=&x.b;f:=func(){x.b++};f();println(*p)"},
		{"copy overlaps", "p:=&x.b;q:=p;add(q,&x.b)"},
		{"replace", "p:=&x.b;p=&x.a[0];x.a[0]++;*p++"},
		{"deferred overlap", "p:=&x.b;defer add(p,&x.b)"},
		{"send", "p:=&x.b;c:=make(chan *int,1);c<-p"},
		{"escape", "p:=&x.b;return p"},
		{"spawn", "p:=&x.b;go inc(p)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type Pair struct{a [2]int;b int}
func inc(p *int){*p++}
func index()int{return 1}
func add(p,q *int){*p+=*q}
func write(p *int,s []int){*p++;s[1]++}
func both(p *int,x *Pair){*p++;x.b++}
func sample()*int{
	var x Pair
	_=x
	`+tc.body+`
	return new(int)
}
func main(){p:=sample();println(*p)}`)
			rejectProfiles(t, dir)
		})
	}
}
