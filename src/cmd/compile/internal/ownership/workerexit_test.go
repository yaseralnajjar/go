// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestWorkerExit(t *testing.T) {
	for _, tc := range []struct{ name, code, want string }{
		{"wait", `import "sync"
func main(){var wg sync.WaitGroup
wg.Go(func(){defer println("done");runtime.Goexit();println("wrong")})
wg.Wait();println("joined")}`, "done\njoined\n"},
		// The frontend emits this initializer as a complete statement.
		{"initializer", `import "sync"
func main(){
	var wg sync.WaitGroup
	wg.Go(func(){
		defer println("done")
		if runtime.Goexit();true{println("wrong")}
		println("unreachable")
	})
	wg.Wait()
	println("joined")
}`, "done\njoined\n"},
		{"repeated", `import ("sync";"sync/atomic")
var count atomic.Int64
func add(){count.Add(1)}
func main(){
 for range 32{var wg sync.WaitGroup
 for i:=range 8{wg.Go(func(){defer add();if i<6{runtime.Goexit()};count.Add(17)})}
 wg.Wait()}
 if count.Load()==42*32{println("ok")}}`, "ok\n"},
		{"mixed", `import ("sync";"sync/atomic")
var count atomic.Int64
func add(){count.Add(1)}
func main(){var wg sync.WaitGroup
for i:=range 8{wg.Go(func(){defer add();if i<6{runtime.Goexit()};count.Add(17)})}
wg.Wait();if count.Load()==42{println("ok")}}`, "ok\n"},
		{"recover", `import "sync"
func fail(){panic(1)}
func main(){
	var wg sync.WaitGroup
	wg.Go(func(){
		defer println("first")
		defer func(){if recover()!=nil{println("wrong")}}()
		runtime.Goexit()
	})
	wg.Wait()
	wg.Go(func(){
		defer println("last")
		defer func(){if recover()!=nil{println("caught")}}()
		defer fail()
		runtime.Goexit()
	})
	wg.Wait()
	println("joined")
}`, "first\ncaught\nlast\njoined\n"},
		{"literal", `func main(){ch:=make(chan int);go func(){ch<-1;runtime.Goexit()}();if <-ch==1{println("ok")}}`, "ok\n"},
		{"slice worker", `
func quit(){runtime.Goexit()}
func work(in <-chan []byte, done chan<- int){
	b:= <-in
	defer close(done)
	if len(b)==1 && b[0]==42{quit()}
	done<-1
}
func main(){
	in:=make(chan []byte)
	done:=make(chan int)
	go work(in,done)
	b:=make([]byte,1,8)
	b[0]=42
	in<-b
	if _,ok:= <-done;!ok{println("ok")}
}`, "ok\n"},
		{"named", `func w(ch chan int){ch<-42;runtime.Goexit()}
func main(){ch:=make(chan int);go w(ch);if <-ch==42{println("ok")}}`, "ok\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"runtime\"\n"+tc.code)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestWorkerExitReject(t *testing.T) {
	const prefix = "package main\nimport \"runtime\"\nfunc w(c chan int){runtime.Goexit()}\n"
	for _, tc := range []struct{ name, body string }{
		{"ordinary", "w(c)"},
		{"main", "runtime.Goexit()"},
		{"indirect", "f:=w;f(c)"},
		{"delayed", "defer w(c)"},
		{"goexit address", "f:=runtime.Goexit;f()"},
		{"other runtime", "runtime.GC()"},
		{"runtime constant", "_=runtime.GOOS"},
		{"runtime type", "var v runtime.MemStats;_=v"},
		{"deferred exit", "defer runtime.Goexit()"},
		{"launch exit", "go runtime.Goexit()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", prefix+"func main(){c:=make(chan int);go w(c);"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}

// A valid launch does not certify uses of Goexit elsewhere in a worker.
func TestWorkerExitPositions(t *testing.T) {
	for _, tc := range []struct{ name, stmt string }{
		{"defer", "defer runtime.Goexit()"},
		{"post", "for i:=0;i<1;runtime.Goexit(){i++}"},
		{"deferred helper", "defer finish()"},
		{"closure", "func(){runtime.Goexit()}()"},
		{"indirect", "f:=runtime.Goexit;fp:=&f;(*fp)()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			s := "package main\nimport \"runtime\"\n"
			if tc.name == "deferred helper" {
				s += "func finish(){runtime.Goexit()}\n"
			}
			write(t, dir, "main.go", s+"func w(c chan int){"+tc.stmt+"}\nfunc main(){c:=make(chan int);go w(c)}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}

func TestWorkerExitHelpers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("runtime";"sync")
func fail(){panic(1)}
func inner(n int){
	defer println("inside")
	defer func(){if recover()!=nil{println("recovered")}}()
	if n==0{return}
	if n==2{defer fail()}
	runtime.Goexit()
	println("bad")
}
func middle(n int){
	defer println("middle")
	defer func(){if recover()!=nil{println("wrong")}}()
	inner(n)
	println("continued")
}
func task(){
	defer println("task")
	middle(0)
	middle(1)
	println("bad")
}
func main(){
	var wg sync.WaitGroup
	wg.Go(task)
	wg.Wait()
	wg.Go(func(){defer println("last");middle(2);println("bad")})
	wg.Wait()
	println("joined")
}`)
	checkProfiles(t, dir, "inside\ncontinued\nmiddle\ninside\nmiddle\ntask\nrecovered\ninside\nmiddle\nlast\njoined\n")
}

func TestWorkerExitHelperReject(t *testing.T) {
	const head = "package main\nimport \"runtime\"\n"
	for _, tc := range []struct{ name, source string }{
		{"mixed callers", "func stop(){runtime.Goexit()};func w(c chan int){stop()};func main(){c:=make(chan int);go w(c);stop()}"},
		{"nested helper", "func stop(){runtime.Goexit()};func f(){stop()};func w(c chan int){f()};func main(){c:=make(chan int);go w(c);f()}"},
		{"exported", "func Stop(){runtime.Goexit()};func w(c chan int){Stop()};func main(){c:=make(chan int);go w(c)}"},
		{"escaped", "func stop(){runtime.Goexit()};func w(c chan int){stop()};func main(){c:=make(chan int);go w(c);f:=stop;f()}"},
		{"discarded result", "func stop()int{runtime.Goexit();return 0};func w(c chan int){stop()};func main(){c:=make(chan int);go w(c)}"},
		{"unrooted cycle", "func stop(n int){if n==0{runtime.Goexit()};stop(n-1)};func main(){}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", head+tc.source)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}

func TestChildExit(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"conditional loop", `func child(c chan int,n int){c<-n;runtime.Goexit();println("wrong")}
func parent(c chan int,n int){if n>0{for range n{go child(c,n)}}}
func main(){c:=make(chan int);go parent(c,7);s:=0;for range 7{s+=<-c};if s==49{println("pass")}}`},
		{"range", `func child(c chan int,n int){c<-n;runtime.Goexit();println("wrong")}
func parent(c chan int,n int){
 for i:=range 8{if i==3{runtime.Goexit()};go child(c,n+i)}
 println("wrong")
}
func main(){c:=make(chan int);go parent(c,13);s:=0;for range 3{s+=<-c};if s==42{println("pass")}}`},
		{"forwarded", `func child(c chan int){c<-9;runtime.Goexit();println("wrong")}
func parent(c chan int){go child(c)}
func main(){c:=make(chan int);go parent(c);if <-c==9{println("pass")}}`},
		{"relay", `func quit(){runtime.Goexit()}
func inner(){quit();println("wrong")}
func child(c chan int){c<-9;inner();println("wrong")}
func parent(c chan int){go child(c)}
func launch(c chan int){go parent(c)}
func main(){c:=make(chan int);go launch(c);if <-c==9{println("pass")}}`},
		{"siblings", `func quit(){runtime.Goexit()}
func child(c chan int){c<-20;quit();println("wrong")}
func other(c chan int){c<-22}
func parent(c chan int){go child(c);go other(c)}
func main(){c:=make(chan int);go parent(c);a:=<-c;b:=<-c;if a+b==42{println("pass")}}`},
		{"independent", `func quit(){runtime.Goexit()}
func child(c chan int){c<-20;quit();println("wrong")}
func parent(c chan int){go child(c);c<-22;quit();println("wrong")}
func main(){c:=make(chan int);go parent(c);a:=<-c;b:=<-c;if a+b==42{println("pass")}}`},
		{"conditional launch", `func child(c chan int,n int){c<-n;runtime.Goexit();println("wrong")}
func parent(c chan int,n int){if n>0{go child(c,n)};c<-20}
func main(){c:=make(chan int);go parent(c,0);go parent(c,2);total:=0;for range 3{total+=<-c};if total==42{println("pass")}}`},
		{"conditional", `func stop(n int){if n==0{runtime.Goexit()}}
func child(c chan int,n int){c<-n;stop(n);c<-3}
func parent(c chan int,n int){go child(c,n)}
func main(){c:=make(chan int);go parent(c,0);go parent(c,1);sum:=0;for range 3{sum+=<-c};if sum==4{println("pass")}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"runtime\"\n"+tc.source)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

// The launch captures its scalar before any suspension. The child's
// Goexit must not terminate the parent or resume at the next statement.
func TestChildExitSnapshot(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"rebound argument", "n++;go child(c,n)"},
		{"expression", "go child(c,n+1)"},
		{"conditional rebound", "if n>0{n++;go child(c,n)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "runtime"
func child(c chan int,n int){
 c<-n
 runtime.Goexit()
 println("wrong")
}
func parent(c chan int,n int){
 `+tc.body+`
 n=20
 c<-n
}
func main(){
 c:=make(chan int)
 go parent(c,21)
 a:=<-c
 b:=<-c
 if a+b==42{println("pass")}
}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestChildExitReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"ordinary call", "go child(c, n);child(c,n)"},
		{"deferred call", "go child(c, n);defer child(c,n)"},
		{"conditional synchronous", "if n>0{go child(c,n)}else{child(c,n)}"},
		{"conditional loop call", "if n>0{for range n{go child(c,n);child(c,n)}}"},
		{"indirect", "f:=child;fp:=&f;go (*fp)(c,n)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "runtime"
func child(c chan int,n int){runtime.Goexit()}
func parent(c chan int,n int){`+tc.body+`}
func main(){c:=make(chan int);go parent(c,1)}`)
			rejectProfiles(t, dir)
		})
	}
}
