// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const genericFactoryLibrary = `package leaf
//go:noinline
func Cell[T ~int|~uint8|~uint64](n T)*T{return new(n)}
func Another[T ~int|~uint8|~uint64](n T)*T{return Cell(n)}
func Sum[T ~int|~uint8|~uint64](p,q *T)T{return *p+*q}
`

func TestGenericFactory(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"pair", `a,b:=leaf.Cell(20),leaf.Cell(22);q:=a;if *a==20{q=b};if leaf.Sum(a,q)!=42{return}`},
		{"named", `type Byte uint8;a,b:=leaf.Cell(Byte(40)),leaf.Cell(Byte(2));if leaf.Sum(a,b)!=42{return}`},
		{"nested", `a,b:=leaf.Another(21),leaf.Cell(21);a,b=leaf.Cell(*b+1),leaf.Another(*a-1);if *a!=22||*b!=20{return}`},
		{"replace", `a:=leaf.Cell(0);for i:=range 42{a=leaf.Cell(i+1)};if *a!=42{return}`},
		{"distinct sizes", `a,b:=leaf.Cell(uint8(13)),leaf.Cell(uint64(29));if uint64(*a)+*b!=42{return}`},
		{"discard", `leaf.Cell(4);_=leaf.Cell(5);if *leaf.Cell(42)!=42{return}`},
		{"send", `c:=make(chan *int,1);p:=leaf.Cell(42);c<-p;q:=<-c;if *q!=42{return}`},
		{"pointer slice", `s:=make([]*int,0,2);s=append(s,leaf.Cell(1));s[0]=leaf.Cell(42);if *s[0]!=42{return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", genericFactoryLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){`+tc.body+`;println("ok")}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRejectGenericFactory(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"moved", "", "c:=make(chan *int,1);p:=leaf.Cell(42);c<-p;_=*p"},
		{"aliased", "", "p:=leaf.Cell(41);q:=p;p=leaf.Cell(*p+1);_=*q"},
		{"stack", "func bad[T ~int](v T)*T{return &v}", "a,b:=leaf.Cell(1),bad(2);_=*a+*b"},
		{"relay", "func same[T ~int](p *T)*T{return p}", "a:=leaf.Cell(1);a=same(a);b,c:=same(a),leaf.Cell(2);_=*a+*b+*c"},
		{"nil", "func empty[T ~int]() *T{return nil}", "a,b:=leaf.Cell(1),empty[int]();_=*a+*b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", genericFactoryLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
`+tc.decl+"\nfunc main(){"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}
