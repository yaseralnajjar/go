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
