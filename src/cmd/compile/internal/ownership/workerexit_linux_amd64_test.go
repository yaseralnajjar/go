// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// A borrowed page must outlive the defer and be released before the
// worker's stack is reclaimed. No code after Goexit may execute.
func TestWorkerExitLifetimes(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import ("sync";"runtime";"example.org/check/leaf")
func check(p *leaf.Page){if p[0]==42{println("pass")}}
func main(){
	var wg sync.WaitGroup
	wg.Go(func(){
		p:=leaf.New(42)
		defer check(p)
		runtime.Goexit()
		println("wrong")
	})
	wg.Wait()
}`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "A B 1 write -1 -B -A")
}

func TestWorkerExitHelperLifetimes(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import ("sync";"runtime";"example.org/check/leaf")
func observe(p *leaf.Page,n *int){*n=*n*10+p[0]}
func finish(p *leaf.Page,n *int){if *n==32 && p[0]==1{println("pass")}}
func inner(n *int){
	p:=leaf.New(3)
	defer observe(p,n)
	runtime.Goexit()
}
func outer(n *int){
	p:=leaf.New(2)
	defer observe(p,n)
	inner(n)
	println("wrong")
}
func task(){
	p:=leaf.New(1)
	n:=0
	defer finish(p,&n)
	outer(&n)
	println("wrong")
}
func main(){var wg sync.WaitGroup;wg.Go(task);wg.Wait()}`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "A B 1 2 3 -3 -2 write -1 -B -A")
}

// Keep the parent frame even under optimization. The child uses two
// independent mappings. A helper requests exit while its own allocation
// and the worker's deferred borrow are both live.
func TestChildExitLifetimes(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import ("runtime";"example.org/check/leaf")
func finish(p *leaf.Page){if p[0]==42{println("pass")}}
func stop(){
	p:=leaf.New(2)
	if p[0]==2{runtime.Goexit()}
	println("wrong")
}
func child(c chan int){
	p:=leaf.New(42)
	defer finish(p)
	c<-p[0]
	stop()
	println("wrong")
}
func parent(c chan int){if len(c)>0{return};go child(c)}
func main(){c:=make(chan int);go parent(c);if <-c!=42{println("wrong")}}`)
	checkUnwindTrace(t, dir, "A B -B stack3 1 2 -2 write -1 -stack3 -A")
}
