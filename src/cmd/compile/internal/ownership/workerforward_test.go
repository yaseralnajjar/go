// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestWorkerForward(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"literal", `func w(c chan int){c<-1}
func main(){c:=make(chan int);go func(){w(c)}();if <-c==1{println("ok")}}`},
		{"direction", `func w(x int, in <-chan int, out chan<- int){out<-x+(<-in)}
func main(){
 in,out:=make(chan int),make(chan int)
 x:=20
 go func(){w(2*x,in,out)}()
 in<-2
 if <-out==42{println("ok")}
}`},
		{"close", `func w(c chan<- int){defer close(c);c<-42}
func main(){
 c:=make(chan int)
 go func(){w(c)}()
 sum:=0
 for v:=range c{sum+=v}
 if sum==42{println("ok")}
}`},
		{"groups", `import "sync"
func w(out chan<- *int,n int){out<-new(n)}
func main(){
 var a,b sync.WaitGroup
 c:=make(chan *int,2)
 for i:=range 3{a.Go(func(){w(c,i+1)})}
 for i:=range 6{b.Go(func(){w(c,i+4)})}
 go func(){b.Wait();a.Wait();close(c)}()
 sum:=0
 for p:=range c{sum+=*p}
 if sum==45{println("ok")}
}`},
		{"explicit", `import "sync"
func w(n int, out chan<- int){out<-n}
func main(){
 var g sync.WaitGroup
 c:=make(chan int,3)
 g.Add(3)
 for i:=range 3 {go func(){defer g.Done();w(i+1,c)}()}
 g.Wait()
 close(c)
 sum:=0
 for v:=range c{sum+=v}
 if sum==6{println("ok")}
}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.code)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

// A forwarding goroutine blocked on an unbuffered send at main's
// return must be cancellable even when no receiver ever starts.
func TestWorkerForwardBlocked(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func w(c chan int){c<-1}
func main(){c:=make(chan int);go func(){w(c)}()}`)
	checkProfiles(t, dir, "")
}

func TestWorkerForwardReject(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"side effect", "func side()int{println(1);return 1}", "go func(){w(c,side())}()"},
		{"division", "", "n:=0;go func(){w(c,2/n)}()"},
		{"mutable", "", "n:=0;go func(){w(c,n)}();n++"},
		{"channel observation", "", "go func(){w(c,len(c))}()"},
		{"extra use", "", "go func(){w(c,1);c<-2}()"},
		{"outside close", "", "go func(){w(c,1)}();close(c)"},
		{"other caller", `import "sync"`, "var g sync.WaitGroup;g.Go(func(){w(c,1)});w(c,2);g.Wait()"},
		{"unjoined caller", `import "sync"`, "var g sync.WaitGroup;g.Go(func(){w(c,1)});go w(c,2);g.Wait();close(c)"},
		{"address", `import "sync"`, "var g sync.WaitGroup;g.Go(func(){w(c,1)});f:=w;f(c,2);g.Wait()"},
		{"after close", `import "sync"`, "var g sync.WaitGroup;close(c);g.Go(func(){w(c,1)});g.Wait()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.decl+"\nfunc w(c chan<- int,n int){c<-n}\nfunc main(){c:=make(chan int,2);"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}
