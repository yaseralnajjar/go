// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const initializerLeaf = `package leaf
type Reader interface{Read()int}
type node struct{fn func()int; value int}
func (n *node)Read()int{return n.fn()+n.value}
func source()int{println("source");return 2}
func box(f func()int, v int)Reader{return &node{f,v}}
func pair(x int)Reader{return box(source,x*3+2)}
func wrap(x int)Reader{return pair(x-1)}
func mark(n int)int{println(n);return n}
var first=mark(1)
`
const initializerTail = `
var last=mark(3)
func init(){println("init")}
func Sum()int{return first+last}
`
const initializerMain = `package main
import "example.org/check/leaf"
func main(){if leaf.Sum()==4{println("ok")}}
`

func TestNestedInitializers(t *testing.T) {
	for _, decl := range []string{
		"var Unused=wrap(2)",
		"func construct(n int)Reader{x:=n+1;y:=x*x;v:=pair(x+y);return v};var Unused=construct(2)",
		"func construct(n int)Reader{f:=source;v:=box(f,n);return v};var Unused=construct(first)",
		"func construct(n int)[]Reader{v:=pair(n);r:=[]Reader{v,wrap(n)};return r};var Unused=construct(1)",
		"var Unused=func()int{panic(2)}",
		"var Unused=[]struct{f func()int}{{source},{func()int{return mark(2)}}}",
		"var Unused=box(func()int{return source()},2)",
		"func literal()func()int{return func()int{return mark(2)}};var Unused=literal()",
		"var Unused=[]Reader{wrap(2),wrap(3),pair(4)}",
		"var Unused=map[int]Reader{1:wrap(3),2:pair(4)}",
		"func identity(r Reader)Reader{return r};var Unused=identity(identity(wrap(first)))",
		"func argument()int{return 3};var Unused=wrap(argument())",
	} {
		t.Run(decl, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", initializerLeaf+decl+initializerTail)
			write(t, dir, "main.go", initializerMain)
			checkProfiles(t, dir, "1\n3\ninit\nok\n")
		})
	}
}

func TestNestedInitializerReject(t *testing.T) {
	for _, tc := range []struct{ name, decl string }{
		{"called literal", "var A=pair(func()int{return mark(2)}())"},
		{"captured", "func literal(n int)func()int{return func()int{return n}};var A=literal(2)"},
		{"live value", "var A=[]func()int{func()int{return mark(2)}};func init(){println(A[0]())}"},
		{"sibling effect", "var A=box(func()int{return 2},mark(2))"},
		{"called through slot", "var A=func()int{return mark(2)};var B=pair(A())"},
		{"local call", "func f(n int)Reader{v:=mark(n);return wrap(v)};var A=f(2)"},
		{"resolved local call", "func f(n int)Reader{g:=mark;v:=g(n);return wrap(v)};var A=f(2)"},
		{"ignored local", "func ignore(n int)Reader{return wrap(1)};func f()Reader{x:=mark(2);return ignore(x)};var A=f()"},
		{"cached local", "func f(n int)Reader{x:=n+2;return wrap(x)};var A=f(1);var B=f(mark(2))"},
		{"local panic", "func f(n int)Reader{x:=1/n;return wrap(x)};var A=f(0)"},
		{"local cycle", "func f(n int)Reader{x:=g(n);return x};func g(n int)Reader{y:=f(n);return y};var A=g(1)"},
		{"retained local", "func f(n int)Reader{x:=wrap(n);return x};var A=f(2);func init(){_=A}"},
		{"cached call", "var A=wrap(1);var B=wrap(mark(2))"},
		{"nested effect", "func call()Reader{return wrap(mark(2))};var A=call()"},
		{"hidden effect", "func call()Reader{return box(source,source())};var A=call()"},
		{"unused argument", "func discard(x int)Reader{return pair(3)};var A=discard(mark(2))"},
		{"panic", "func fail()int{panic(1)};var A=pair(fail())"},
		{"division", "func ratio(v int)int{return 1/v};var A=wrap(ratio(0))"},
		{"negative shift", "func shift(v int)int{return 1<<v};var A=wrap(shift(-1))"},
		{"bounds", "func at(v int)int{return [1]int{1}[v]};var A=wrap(at(1))"},
		{"self recursion", "func recurse()Reader{return recurse()};var A=recurse()"},
		{"mutual recursion", "func f()Reader{return g()};func g()Reader{return f()};var A=f()"},
		{"indirect", "func apply(f func(int)Reader)Reader{return f(2)};var A=apply(wrap)"},
		{"read in init", "var A=wrap(1);func init(){_=A}"},
		{"read through alias", "var A=wrap(1);var B=A;func init(){_=B}"},
		{"write in init", "var A=wrap(1);func init(){A=nil}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", initializerLeaf+tc.decl+initializerTail)
			write(t, dir, "main.go", initializerMain)
			rejectProfiles(t, dir)
		})
	}
}

// Unselected declarations with no initializer require neither a store
// nor a slot. Keep every call to user code in initialization order.
func TestZeroValueDependencies(t *testing.T) {
	for _, decl := range []string{
		"var Hook func(any,error)error",
		"var data []*int;var index map[int]*int",
		"var a,b *int;var ch chan *int",
		"var reader Reader;var Another=reader",
		"var Φ func(int)int;func unused()int{return Φ(2)}",
	} {
		t.Run(decl, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", initializerLeaf+decl+initializerTail)
			write(t, dir, "main.go", initializerMain)
			checkProfiles(t, dir, "1\n3\ninit\nok\n")
		})
	}
}

func TestZeroValueDependencyReject(t *testing.T) {
	for _, tc := range []struct{ name, decl string }{
		{"read", "func init(){println(Hook==nil)}"},
		{"write", "func init(){Hook=source}"},
		{"closure", "func init(){func(){println(Hook==nil)}()}"},
		{"called", "var value=Hook()"},
		{"through alias", "var another=Hook;func init(){println(another==nil)}"},
		{"generic", "func get[T any]()func()int{return Hook}"},
		{"generic receiver", "type G[T any] struct{};func(G[T])Call()int{return Hook()}"},
		{"generic closure", "func Get[T any]()func()int{return func()int{return Hook()}}"},
		{"address", "func unused() *func()int{return &Hook}"},
		{"named blank", "var _=Hook()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", initializerLeaf+"var Hook func()int\n"+tc.decl+initializerTail)
			write(t, dir, "main.go", initializerMain)
			rejectProfiles(t, dir)
		})
	}
}
