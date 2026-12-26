// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestWorkerForwardStream(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"
func produce(c chan<- *int, i int) {
 for j:=range 4096 { c<-new(i*4096+j+1) }
}
func main(){
 var first,rest sync.WaitGroup
 c:=make(chan *int,3)
 first.Go(func(){produce(c,0)})
 for i:=range 3 {rest.Go(func(){produce(c,i+1)})}
 go func(){first.Wait();rest.Wait();close(c)}()
 n,sum:=0,0
 for p:=range c{n++;sum+=*p}
 if n==16384&&sum==n*(n+1)/2{println("ok")}
}`)
	checkWaiterStream(t, dir)
}

func TestWorkerForwardCancel(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"
func send(out chan<- *int,ready chan<- int){
 for i:=range 4{out<-new(i)}
 p:=new(4)
 ready<-1
 out<-p
 println("unexpected completion")
}
func main(){
 var g sync.WaitGroup
 c:=make(chan *int,4)
 ready:=make(chan int)
 g.Go(func(){send(c,ready)})
 go func(){g.Wait();close(c);println("unexpected close")}()
 if <-ready==1{println("ok")}
}`)
	checkFiveMessages(t, dir, 8)
}
