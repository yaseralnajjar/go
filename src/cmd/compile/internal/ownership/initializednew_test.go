// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const newLibrary = `package leaf
type Point struct{X,Y int}
func Next(p *int)int{*p++;return *p}
func Add(p *int,bad bool)int{if bad{panic("stop")};return *p+1}
//go:noinline
func Cell(v int)*int{return new(v)}
func Copy(v Point)*Point{return new(v)}
`

func TestInitializedNew(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"literal", `p:=new(21);*p*=2;if *p!=42{return}`},
		{"float", `p:=new(-3.5);if *p!=-3.5{return}`},
		{"variable", `x:=41;p:=new(x);x++;if *p!=41||x!=42{return}`},
		{"aggregate", `v:=leaf.Point{X:42};p:=leaf.Copy(v);v.X++;if p.X!=42||v.X!=43{return}`},
		{"temp", `if *leaf.Cell(42)!=42{return}`},
		{"call", `x:=new(40);p:=new(leaf.Next(x));if *x!=41||*p!=41{return}`},
		{"replace", `p:=new(40);p=new(*p+2);if *p!=42{return}`},
		{"iterations", `p:=new(1);for range 41{p=new(*p+1)};if *p!=42{return}`},
		{"send", `c:=make(chan *int,1);p:=new(42);c<-p;q:=<-c;if *q!=42{return}`},
		{"tuple", `a,b:=new(20),new(22);a,b=new(*b),new(*a);if *a!=22||*b!=20{return}`},
		{"tuple order", `p:=new(40);a,b:=new(leaf.Next(p)),new(leaf.Next(p));if *a!=41||*b!=42||*p!=42{return}`},
		{"tuple repeated", `a:=leaf.Cell(40);a,a=new(*a+1),new(*a+2);if *a!=42{return}`},
		{"tuple roots", `a,b:=leaf.Cell(20),leaf.Cell(22);var q *int;if *a==20{q=b}else{q=a};if sum(a,q)!=42{return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", newLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func sum(p,q *int)int{return *p+*q}
func main(){var _ leaf.Point;`+tc.body+`;println("ok")}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRejectInitializedNew(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"moved", `c:=make(chan *int,1);p:=new(42);c<-p;_=*p`},
		{"borrow", `p:=new(41);q:=p;p=new(*p+1);_=*q`},
		{"indirect", `p:=new(42);q:=new(p);_=**q`},
		{"contains pointer", `p:=new(42);v:=struct{P *int}{p};q:=new(v);_=q.P`},
		{"tuple write", `a,b:=leaf.Cell(20),leaf.Cell(22);var q *int;if *a==20{q=b}else{q=a};leaf.Next(a);_=*q`},
		{"tuple replace", `a,b:=leaf.Cell(20),leaf.Cell(22);var q *int;if *a==20{q=b}else{q=a};a,b=b,a;_=*q`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", newLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){var _ leaf.Point;`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}
