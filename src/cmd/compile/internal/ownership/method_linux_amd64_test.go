// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"testing"
)

// The receiver is copied but owners created inside the method still need
// their normal scope drops, including when the caller is a worker.
func TestScalarMethodScopeDrop(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type N int
func(n N) Score()int{
	m:=make(map[int]int);for i:=range 129{m[i]=i+int(n);if n==3 && i==97{return m[i]}};return m[128]
}
func worker(c chan int){v:=N(3).Score()+N(4).Score();c<-v;<-c}
func main(){c:=make(chan int);go worker(c);v:=<-c;if v==232{println("pass")}}
`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		checkWorkerPools(t, filepath.Join(dir, "app"), 0, 0)
	}
}

// The selected method's map dies at return. The worker's unrelated owner
// survives both dispatches and is released when the parked worker exits.
func TestLocalScalarInterfaceWorkerDrop(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type I interface{Score()int}
type A int
type B uint8
func(a A)Score()int{m:=make(map[int]int);for i:=range 129{m[i]=int(a)+i};return m[128]}
func(b B)Score()int{m:=make(map[int]int);for i:=range 257{m[i]=int(b)-i;if i==256{return m[i]}};return 0}
func cell()*int{return new(int)}
func worker(c chan int){
	p:=cell();*p=10
	for i:=range 2 {
		k:=<-c
		var x I=A(i+2)
		if k!=0 {x=B(i+3)}
		v:=x.Score();c<-v+*p
	}
	<-c;*p=99
}
func main(){
	c:=make(chan int);go worker(c);c<-0;a:=<-c;c<-1;b:=<-c
	if a==140 && b== -242 {println("pass")}
}
`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		checkWorkerPools(t, filepath.Join(dir, "app"), 1, 0)
	}
}

// A concrete pointer stored in an interface can borrow for the call.
// Moving its source into a channel must wait for the last such use.
// The final interface owns the received object until main returns.
func TestInterfacePointerHandoff(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
type Page [2048]int
func New()*Page{return new(Page)}
func (p *Page)Add(k int)int{p[2047]+=k;return p[2047]}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type Adder interface{Add(int)int}
func work(c chan *leaf.Page){
	p:= <-c
	var any Adder=p
	if any.Add(12)!=22{return}
	c<-p
}
func main(){
	c:=make(chan *leaf.Page)
	go work(c)
	p:=leaf.New()
	var first Adder=p
	if first.Add(10)!=10{return}
	c<-p
	q:= <-c
	var last Adder=q
	if last.Add(20)==42{println("pass")}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "A 1 B write -1 -B -A")
	}
}
