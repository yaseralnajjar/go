// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"path/filepath"
	"testing"
)

func TestChainDropBudget(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Node struct{value int;next *Node}
func run(n int,stop bool)(ok bool){
	defer func(){if recover()!=nil{ok=true}}()
	var h *Node
	for i:=range n{h=&Node{i,h}}
	if stop{panic(1)}
	if h!=nil{return h.value==n-1}
	return false
}
func main(){for i:=range 80{if !run(131072,i%2==0){return}};println("ok")}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		cmd := testenv.Command(t, "sh", "-c", `ulimit -v 32768 && exec "$1"`, "sh", filepath.Join(dir, "app"))
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != "ok\n" {
			t.Fatalf("run %v: %v %q", flags, err, out)
		}
	}
}

// Sending the final scalar releases the chain before the receiver
// prints. A subsequent blocking receive must not prolong the loan.
func TestChainWorkerRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Node struct{value int;next *Node}
func worker(c chan int){
	var h *Node
	for i:=range 100{h=&Node{i,h}}
	if h!=nil{c<-h.value}
	<-c
}
func main(){c:=make(chan int);go worker(c);if <-c==99{println("pass")}}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		checkWorkerPools(t, filepath.Join(dir, "app"), 0, 0)
	}
}

// A multi-field payload has one backing allocation. A parked worker
// keeps it alive until cancellation. Unwinding a private chain must
// release it without a recursive walk or an auxiliary allocation.
func TestChainRecordCleanup(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type node struct{x int; link *node; y int; z bool}
func build(n int,fail bool)(ok bool){
	defer func(){if recover()!=nil{ok=true}}()
	var head *node
	for i:=range n{head=&node{i,head,-i,i%2==0}}
	if fail{panic(1)}
	return head!=nil&&head.x==n-1&&head.y==1-n&&!head.z
}
func produce(c chan int){
	var head *node
	for i:=range 100{head=&node{i,head,-i,i%2==0}}
	if head!=nil{c<-head.x-head.y}
	<-c
	if head!=nil{println(head.x,head.y)}
}
func main(){
	for i:=range 20{if !build(131072,i%2==0){return}}
	c:=make(chan int)
	go produce(c)
	if <-c==198{println("pass")}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		bin := filepath.Join(dir, "app")
		cmd := testenv.Command(t, "sh", "-c", `ulimit -v 32768 && exec "$1"`, "sh", bin)
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != "pass\n" {
			t.Fatalf("%v: %v %q", flags, err, out)
		}
		checkWorkerPools(t, bin, 0, 1)
	}
}
