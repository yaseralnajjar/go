// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

func TestSharedTrySelect(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func next(p *int) int { *p++; return *p }
func idle(c chan int) {}
func main() {
	c := make(chan int, 1)
	go idle(c)
	n, total := 0, 0
	for range 100 {
		select {case c <- next(&n): default: return}
		select {default: break; case c <- next(&n): return}
		select {case v := <-c: total += v; default: return}
		select {case <-c: return; default:}
	}
	c <- 2
	select {case v := <-c: if total == 10000 && v == 2 && n == 200 { println("pass") }; default:}
}`)
	compareOutputs(t, dir, "pass\n")
}

func TestSharedTrySelectWorker(t *testing.T) {
	// In the cooperative runtime main always parks before its worker
	// runs. Check that a rendezvous with a queued peer is ready even
	// though len(c) is zero.
	for _, tc := range []struct{ name, worker, main string }{
		{"sender", "select {case c<-7: default: println(\"wrong\")}", "n:=<-c; if n==7 {println(\"pass\")}"},
		{"receiver", "select {case n:=<-c: if n==7 {println(\"pass\")}; default: println(\"wrong\")}", "c<-7"},
		{"unready", "c<-7", "select{case c<-9: println(\"wrong\");default:};n:=<-c;if n==7 {println(\"pass\")}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc w(c chan int){"+tc.worker+"}\nfunc main(){c:=make(chan int);go w(c);"+tc.main+"}")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v\n%s", flags, err, out)
				}
				if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "pass\n" {
					t.Fatalf("run %v: %v %q", flags, err, out)
				}
			}
		})
	}
}

func TestSharedTrySelectReject(t *testing.T) {
	for _, tc := range []struct{ name, kind, code, want string }{
		{"pointer", "*int", "p:=new(int);select{case c<-p:default:}", "unsupported statement SELECT"},
		{"two destinations", "int", "select{case _,ok:=<-c:_=ok;default:}", "single-value receive"},
		{"moved", "int", "p:=new(int);select{case c<-0:q:=p;d:=make(chan *int,1);d<-q;default:};_=*p", "expected a live owner"},
		{"private", "int", "q:=make(chan int,1);select{case q<-0:default:}", "direct send on the shared channel"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc w(c chan "+tc.kind+"){}\nfunc main(){c:=make(chan "+tc.kind+");go w(c);"+tc.code+"}")
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want %q: %v\n%s", tc.want, err, out)
			}
		})
	}
}

func TestSharedTrySelectBranches(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func idle(c chan int) {}
func main() {
	c:=make(chan int,1)
	go idle(c)
	total:=0
	for i:=range 6 {
		c<-i
		switch {
		case i<5:
			select {
			case v:=<-c:
				switch v {
				case 1: continue
				case 2: break
				}
				total+=v
				break
			default: return
			}
			total+=10
		default: <-c
		}
		total++
	}
	if total==54 {println("pass")}
}`)
	compareOutputs(t, dir, "pass\n")
}

// Neither a nonblocking select nor a send followed by a receive from the
// same buffer establishes progress for a cooperative scheduler.
func TestWorkerProgress(t *testing.T) {
	for _, tc := range []struct{ name, code, want string }{
		{"poll", `func w(c chan int){c<-1}
func main(){c:=make(chan int);go w(c);for {select{case <-c:return;default:}}}`, "main reaches potentially unbounded function"},
		{"cycle", `func w(c chan int){c<-1;for{c<-2;<-c}}
func main(){c:=make(chan int,1);go w(c);<-c}`, "worker reaches potentially unbounded function"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.code)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, tc.want) {
					t.Fatalf("want %q: %v\n%s", tc.want, err, out)
				}
			}
		})
	}
}

// The end condition looks constant, but each default arm reverses the
// increment. Treat every three-clause for as potentially unbounded even
// if the update is hidden in a closure or a call.
func TestWorkerPollingLoop(t *testing.T) {
	for _, update := range []string{"i--", "dec(&i)", "func(){i--}()"} {
		t.Run(update, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func w(c chan int){c<-1}
func dec(p *int){*p--}
func main(){
	c:=make(chan int)
	go w(c)
	for i:=0;i<1;i++ {
		select {case <-c: return; default: `+update+` }
	}
}`)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "main reaches potentially unbounded function") {
					t.Fatalf("%v: expected unbounded main: %v\n%s", flags, err, out)
				}
			}
		})
	}
}
