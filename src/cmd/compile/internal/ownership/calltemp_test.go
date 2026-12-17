// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const callTempSource = `package main
import "example.org/check/leaf"
func get(p *int)int{return *p}
func load[T ~int](p *T)T{return *p}
func pair(p,q *int)int{*p++;return *p+*q}
func read(p *int)int{a:=p;q:=a;b:=p;return get(q)+get(b)}
func value(p *leaf.Point)int{return p.X+p.Y}
func at(a *[4]int)int{return a[2]}
func valid(p *bool)bool{return *p}
func equal(p *float64,n float64)bool{return *p==n}
func main(){`

func TestCallTemps(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"zero", "if leaf.Next(new(int))!=1{return}"},
		{"chain", "if read(new(21))!=42{return}"},
		{"same value", "x:=20;if pair(new(x),new(x))!=41||x!=20{return}"},
		{"nested", "if leaf.Next(new(leaf.Next(new(40))))!=42{return}"},
		{"generic", "if load(new(42))!=42{return}"},
		{"float", "if !equal(new(-3.5),-3.5){return}"},
		{"field", "if value(&leaf.Point{Y:40,X:2})!=42{return}"},
		{"method", "if (&leaf.Point{X:40,Y:2}).Sum()!=42{return}"},
		{"copied", "p:=leaf.Point{X:40,Y:2};if value(new(p))!=42{return}"},
		{"array", "if at(&[4]int{2:42})!=42||at(new([4]int{2:42}))!=42{return}"},
		{"loop", "v:=0;for i:=range 6{v+=read(new(i+1))};if v!=42{return}"},
		{"short circuit", "p:=new(41);if *p==0&&valid(new(leaf.Next(p)==42)){return};if leaf.Next(p)!=42{return}"},
		{"initializer order", "p:=new(0);if pair(new(leaf.Next(p)),new(10*leaf.Next(p)))!=22||*p!=2{return}"},
		{"existing owner", "p:=new(20);if pair(p,new(*p+1))!=42||*p!=21{return}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", newLibrary+"func (p *Point)Sum()int{return p.X+p.Y}")
			write(t, dir, "main.go", callTempSource+tc.body+`;println("ok")}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestCallTempsReject(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"deferred", "", "defer leaf.Next(new(1))"},
		{"deferred literal", "", "defer value(&leaf.Point{X:42})"},
		{"relay", "func id(p *int)*int{return p}", "p:=id(new(21));println(*p)"},
		{"field relay", "func field(p *leaf.Point)*int{return &p.X}", "p:=field(&leaf.Point{X:42});println(*p)"},
		{"moved", "", "p:=new(42);c:=make(chan *int,1);c<-p;println(get(new(*p)))"},
		{"moved literal", "", "p:=new(42);c:=make(chan *int,1);c<-p;println(value(&leaf.Point{X:*p}))"},
		{"borrow", "", "p:=new(20);q:=p;v:=get(new(leaf.Next(p)));println(v,leaf.Next(q))"},
		{"siblings", "", "p:=new(20);a,b:=p,p;println(get(new(leaf.Next(a))),get(b))"},
		{"literal", "", "p:=new(20);q:=p;v:=value(&leaf.Point{X:leaf.Next(p)});println(v,leaf.Next(q))"},
		{"retained", "var saved *int\nfunc save(p *int){saved=p}", "save(new(21))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", newLibrary)
			write(t, dir, "main.go", callTempSource+tc.body+"}\n"+tc.decl)
			rejectProfiles(t, dir)
		})
	}
}

func TestCallTempOrderReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"first writes", "x:=pair(new(leaf.Next(a)),new(*b))"},
		{"last writes", "x:=pair(new(*b),new(leaf.Next(a)))"},
		{"eager", "x:=mix(leaf.Next(a)+1,new(*b))"},
		{"nested", "x:=pair(new(get(new(leaf.Next(a)))),new(*b))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", newLibrary)
			write(t, dir, "main.go", callTempSource+"p:=new(20);a,b:=p,p;"+tc.body+`
 println(x,get(a),get(b))
}
func mix(n int,p *int)int{return n+*p}
`)
			rejectProfilesWith(t, dir, "overlapping exclusive borrows in call")
		})
	}
}
