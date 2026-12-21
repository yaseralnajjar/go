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
		{"early dispatch", "type T int;type I interface{ Invoke()int };func(T)Invoke()int{return call(41)};func early(x I)int{return x.Invoke()};var before=early(T(0));var call=inc", "_=before"},
		{"zero value", "var call func(int)int", ""},
		{"exported mutable", "var Public=inc;var call=Public", "Public=dec"},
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

func TestImportedStaticFunctions(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"private target", "func inc(n int)int{return n+1};var Apply=inc", "if leaf.Apply(41)!=42{return}"},
		{"alias chain", "func inc(n int)int{return n+1};var a=inc;var Apply=a", "if leaf.Apply(41)!=42{return}"},
		{"callback", "func inc(n int)int{return n+1};var Apply=inc", "if twice(40,leaf.Apply)!=42{return}"},
		{"partial view", "func tail(s []byte)[]byte{if len(s)>0{return s[1:]};return s};var Apply=tail", "p:=make([]byte,131073);p[1]=42;v:=leaf.Apply(p);if len(v)!=131072||v[0]!=42{return}"},
		{"fresh owner", "func makeInt(n int)*int{p:=new(int);*p=n;return p};var Apply=makeInt", "p:=leaf.Apply(42);if *p!=42{return}"},
		{"initializer", "func inc(n int)int{return n+1};var Apply=inc;var Answer=Apply(41)", "if leaf.Answer!=42||leaf.Apply(40)!=41{return}"},
		{"template", "type Input interface{ReadInt()int};func read(x Input)int{return x.ReadInt()};var Apply=read", "if leaf.Apply(value(42))!=42{return}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", "package leaf\n"+tc.decl)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type value int
func(v value)ReadInt()int{return int(v)}
func twice(n int,f func(int)int)int{return f(f(n))}
func main(){`+tc.body+`;println("ok")}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRejectImportedStaticFunctions(t *testing.T) {
	for _, body := range []string{"leaf.Apply=dec", "leaf.Apply=nil", "p:=&leaf.Apply;*p=dec", "leaf.Apply,leaf.Apply=dec,dec", "f:=func(){leaf.Apply=dec};f()"} {
		t.Run(body, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", "package leaf\nfunc inc(n int)int{return n+1};var Apply=inc")
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func dec(n int)int{return n-1}
func main(){`+body+`;println(leaf.Apply(41))}`)
			rejectProfilesWith(t, dir, "imported static function binding")
		})
	}
}

func TestStaleStaticFunction(t *testing.T) {
	const decl = `
func first(a,b []byte)[]byte{return a}
func second(a,b []byte)[]byte{return b}
func Pair(a,b []byte){if len(a)>0&&len(b)>0{a[0]=1;b[0]=2}}
var Choose=`
	checkStaleEffect(t, decl+"first", decl+"second", "a:=make([]byte,2);b:=make([]byte,3);v:=leaf.Choose(a,b);leaf.Pair(v,b);if a[0]==1&&b[0]==2", "overlapping exclusive")
}

func TestStaticFunctionAliases(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func inc(n int)int{return n+1}
var Apply=inc`)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
var a=leaf.Apply
var b=a
var Answer=b(40)
func Worker(c chan int,n int){c<-a(n)}`)
	write(t, dir, "main.go", `package main
import "example.org/check/mid"
func main(){c:=make(chan int);go mid.Worker(c,mid.Answer);if <-c==42{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}
