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
func Make(x int)*Point{return &Point{X:x,Y:x+1}}
`

func TestInitializedNew(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"owned fields", `type box struct{P *int;Q *leaf.Point};x:=new(39);a:=box{new(leaf.Next(x)),&leaf.Point{Y:leaf.Next(x),X:leaf.Next(x)}};b:=a;if *b.P!=40||b.Q.Y!=41||b.Q.X!=42{return}`},
		{"keyed owner array", `x:=new(39);a:=[3]*int{2:new(leaf.Next(x)),0:new(leaf.Next(x)),new(leaf.Next(x))};b:=a;if *b[2]!=40||*b[0]!=41||*b[1]!=42{return}`},
		{"nested replacement", `type box struct{P *int};a:=[1]box{{new(41)}};a[0]=box{new(*a[0].P+1)};if *a[0].P!=42{return}`},
		{"keyed", `x:=new(40);p:=&leaf.Point{Y:leaf.Next(x),X:leaf.Next(x)};if p.X!=42||p.Y!=41||*x!=42{return}`},
		{"array", `p:=&[4]int{3:42,0:1};if p[0]!=1||p[1]!=0||p[3]!=42{return}`},
		{"field order", `p:=&leaf.Point{X:40,Y:2};p=&leaf.Point{X:p.Y,Y:p.X};if p.X!=2||p.Y!=40{return}`},
		{"nested", `p:=&struct{V leaf.Point}{leaf.Point{X:42}};if p.V.X!=42{return}`},
		{"factory", `p:=leaf.Make(41);if p.X!=41||p.Y!=42{return}`},
		{"mixed tuple", `i:=new(40);p,x:=&leaf.Point{X:leaf.Next(i)},new(leaf.Next(i));if p.X!=41||*x!=42{return}`},
		{"swap", `p,q:=&leaf.Point{X:41},&leaf.Point{X:42};p,q=&leaf.Point{X:q.X},&leaf.Point{X:p.X};if p.X!=42||q.X!=41{return}`},
		{"duplicate", `p:=leaf.Make(40);p,p=&leaf.Point{X:p.X+1},&leaf.Point{X:p.X+2};if p.X!=42{return}`},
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
		{"nested moved", `a:=[1]*int{new(42)};b:=a;_=*a[0]+*b[0]`},
		{"nested alias", `a:=[1]*int{new(41)};q:=a[0];a=[1]*int{new(*a[0]+1)};_=*q`},
		{"literal moved", `c:=make(chan *leaf.Point,1);p:=&leaf.Point{X:42};c<-p;_=p.X`},
		{"literal borrow", `p:=&leaf.Point{X:42};q:=p;p=&leaf.Point{X:p.X-1};_=q.X`},
		{"literal field", `p:=&leaf.Point{X:42};q:=&p.X;p=&leaf.Point{X:41};_=*q`},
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
