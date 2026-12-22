// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"testing"
)

func TestSharedDrain(t *testing.T) {
	for _, capacity := range []int{0, 1, 3, 256, 257, 1025} {
		t.Run(fmt.Sprint(capacity), func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(`package main
type Number int16
type OK bool
func produce(c chan<- Number){
	for i:=range 700{c<- Number(i-350)}
	close(c)
}
func main(){
	c:=make(chan Number,%d)
	go produce(c)
	var ok OK
	var value Number
	value,ok=<-c
	if !ok||value!=-350{return}
	sum:=0
	for v:=range c{
		if v==0 {continue}
		sum+=int(v)
		if v==10{break}
	}
	for value=range c{sum+=int(value)}
	if value!=349||sum!=0||len(c)!=0||cap(c)!=%d{return}
	value,ok=<-c
	if ok||value!=0{return}
	x:=<-c
	if x!=0{return}
	select{case x=<-c:if x!=0{return};default:return}
	select{case x,ok:=<-c:if x!=0||ok{return};default:return}
	for range c{return}
	println("pass")
}`, capacity, capacity))
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestClosedBool(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func finish(c chan bool){c<-false;c<-true;close(c)}
func main(){
	c:=make(chan bool,1)
	go finish(c)
	x,ok:=<-c
	if x||!ok{return}
	x,x=<-c
	if !x{return}
	x,x=<-c
	if x{return}
	println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestCloseQueuedReceivers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func listen(c <-chan int){for range c{println("unexpected")}}
func finish(c chan<- int){close(c)}
func main(){
	c:=make(chan int)
	for range 63{go listen(c)}
	go finish(c)
	v,ok:=<-c
	if !ok&&v==0{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestReceiveReady(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func idle(c <-chan int){}
func main(){
	c:=make(chan int,1)
	go idle(c)
	x,ok:=7,true
	select{case x,ok=<-c:return;default:}
	if x!=7||!ok{return}
	c<-0
	select{case x,ok=<-c:if x==0&&ok{println("pass")};default:return}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestSelectIndexedStatus(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func idle(c <-chan int){}
func main(){
	c:=make(chan int,1)
	go idle(c)
	var a [1]bool
	select{case _,a[0]=<-c:return;default:}
	if a[0]{return}
	c<-7
	select{case _,a[0]=<-c:default:return}
	if !a[0]{return}
	close(c)
	select{case _,a[0]=<-c:default:return}
	if !a[0]{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestMainCloses(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func read(c <-chan int){for v:=range c{if v!=9{println("bad")}}}
func main(){
	c:=make(chan int)
	go read(c)
	c<-9
	close(c)
	if v,ok:=<-c;ok||v!=0{return}
	for range c{return}
	println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

// A deferred close follows the same ordering as other defers. Compare
// the complete output after draining each channel with ordinary Go.
func TestDeferredClose(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"main", `func wait(in <-chan int,ready chan<- int){
			v:=<-in;ready<-v
			for range in{}
		}
		func main(){
			in:=make(chan int);ready:=make(chan int)
			defer close(in)
			go wait(in,ready)
			in<-41
			n:=<-ready;println(n)
		}`},
		{"after join", `import "sync"
		func main(){
			out:=make(chan int,2)
			var wg sync.WaitGroup
			wg.Go(func(){out<-41})
			wg.Wait()
			defer close(out)
			out<-42
			a:=<-out;b:=<-out
			println(a,b)
		}`},
		{"buffered", `func send(out chan<- int) {
			defer close(out)
			for i:=range 1024{out<-i}
		}
		func main(){
			out:=make(chan int,4);go send(out)
			n:=0;for x:=range out{n+=x}
			v,ok:=<-out;println(n,v,ok)
		}`},
		{"empty", `func send(out chan<- int){
			defer close(out)
		}
		func main(){out:=make(chan int);go send(out);x,ok:=<-out;println(x,ok)}`},
		{"literal", `func main(){
			out:=make(chan int)
			go func(){defer close(out);out<-42}()
			n:=0;for x:=range out{n+=x};println(n)
		}`},
		{"early", `func send(out chan<- int, stop int){
			defer close(out)
			defer println("done")
			for i:=range 64{if i==stop{return};out<-i}
		}
		func main(){
			out:=make(chan int,4);go send(out,9)
			n:=0;for x:=range out{n+=x};println(n)
		}`},
		{"goexit", `import "runtime"
		func send(out chan<- int){
			defer close(out)
			out<-17
			runtime.Goexit()
		}
		func main(){out:=make(chan int);go send(out);n:=0;for x:=range out{n+=x};println(n)}`},
		{"panic", `func send(out chan<- int){
			defer close(out)
			defer func(){if recover()!=nil{println("recovered")}}()
			out<-19
			panic(1)
		}
		func main(){out:=make(chan int);go send(out);n:=0;for x:=range out{n+=x};println(n)}`},
		{"two", `func send(a,b chan<- int){
			defer close(a)
			defer close(b)
			a<-3;b<-5
		}
		func main(){a:=make(chan int,1);b:=make(chan int,1);go send(a,b)
			sum:=0;for v:=range a{sum+=v};for v:=range b{sum+=v};println(sum)
		}`},
		{"pointers", `func cell(i int)*int{return new(i)}
		func send(out chan<- *int){
			defer close(out)
			for i:=range 1024{p:=cell(i);out<-p}
		}
		func main(){
			out:=make(chan *int,4);go send(out)
			n:=0;for x:=range out{n+=*x};println(n)
		}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.src)
			for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
				compareAppendOutput(t, dir, flags...)
			}
		})
	}
}

func TestDeferredCloseReject(t *testing.T) {
	for _, tc := range []struct{ name, body, main string }{
		{"main double", "defer close(a)", "defer close(a)"},
		{"main unjoined", "a<-1", "defer close(a)"},
		{"main deferred then direct", "b<-1", "defer close(a);close(a)"},
		{"duplicate", "defer close(a);defer close(a)", ""},
		{"direct", "defer close(a);close(a)", ""},
		{"late", "close(a);defer close(a)", ""},
		{"conditional", "if len(b)==0{defer close(a)}", ""},
		{"repeated", "for range 2{defer close(a)}", ""},
		{"reassign", "defer close(a);a=b;a<-1", ""},
		{"second sender", "defer close(a);a<-1", "go send(a,b)"},
		{"mixed senders", "defer close(a)", "go func(){a<-1}()"},
		{"main sends", "defer close(a)", "a<-1"},
		{"main closes", "defer close(a)", "close(a)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func send(a,b chan int){`+tc.body+`}
func main(){a:=make(chan int,2);b:=make(chan int,2);go send(a,b);`+tc.main+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestReceiveWordDeclarations(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func send(c chan<- int){c<-42;close(c)}
func main(){
 c:=make(chan int)
 go send(c)
 var x int
 p:=make([]byte,9000)
 x,ok:=<-c
 if x!=42||!ok{return}
 y,ok:=<-c
 if y==0&&!ok&&len(p)==9000{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}
