// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestStaticFunctions(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"alias", "var first=inc;var call=first", "if call(40)!=41||first(41)!=42{return}"},
		{"literal", "var call=func(n int)int{return n+1}", "if call(41)!=42{return}"},
		{"initializer", "var call=inc;var v=call(40);func init(){v=call(v)}", "if v!=42{return}"},
		{"callback", "var call=inc;func twice(n int,f func(int)int)int{return f(f(n))}", "if twice(40,call)!=42{return}"},
		{"view", "var call=tail;func tail(p []byte)[]byte{if len(p)==0{return p};return p[1:]}", "p:=make([]byte,131073);p[1]=42;v:=call(p);if len(v)!=131072||v[0]!=42{return}"},
		{"worker", "var call=inc;func work(c chan int){c<-call(41)}", "c:=make(chan int);go work(c);if <-c!=42{return}"},
		{"owner", "var call=fresh;func fresh(n int)*int{p:=new(int);*p=n;return p}", "p:=call(42);if *p!=42{return}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc inc(n int)int{return n+1}\n"+tc.decl+"\nfunc main(){"+tc.body+";println(\"ok\")}")
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestStaticFunctionDependency(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
var call=inc
func inc(x int)int{return x+1}
func Apply(x int)int{return call(x)}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){if leaf.Apply(41)==42{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRejectStaticFunctions(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"write", "var call=inc", "call=dec"},
		{"alias", "var call=inc", "p:=&call;*p=dec"},
		{"parallel assignment", "var call=inc;var other=dec", "other,call=call,other"},
		{"initializer write", "var call=inc;func init(){call=dec}", ""},
		{"closure write", "var call=inc", "f:=func(){call=dec};f()"},
		{"unused write", "var call=inc;func unused(){call=nil}", ""},
		{"capturing", "func get(m int)func(int)int{return func(n int)int{return n+m}};var call=get(2)", ""},
		{"zero value", "var call func(int)int", ""},
		{"exported", "var Public=inc;var call=Public", ""},
		{"method value", "type t int;func(x t)plus(n int)int{return int(x)+n};var call=t(1).plus", ""},
		{"unverified target", "var call=bad;func bad(n int)int{var p *int;return *p}", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func inc(n int)int{return n+1}
func dec(n int)int{return n-1}
`+tc.decl+"\nfunc main(){"+tc.body+";println(call(41))}")
			rejectProfiles(t, dir)
		})
	}
}
