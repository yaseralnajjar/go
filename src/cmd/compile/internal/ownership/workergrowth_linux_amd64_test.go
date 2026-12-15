// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/testenv"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Every worker must start before any of them can complete. Splitting
// this launch into independent batches would deadlock.
func TestWorkerGrowth(t *testing.T) {
	for _, n := range []int{63, 64, 65, 127, 128, 129, 255, 256, 257, 513, 1025} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(`package main
func wait(ready chan<- int,gate <-chan int,out chan<- int,i int){
	ready<-i
	<-gate
	out<-i
}
func main(){
	const n=%d
	ready:=make(chan int)
	gate:=make(chan int)
	out:=make(chan int)
	for i:=range n{go wait(ready,gate,out,i)}
	var started,finished [n]bool
	for range n{v:=<-ready;if v<0||v>=n||started[v]{return};started[v]=true}
	close(gate)
	for range n{v:=<-out;if v<0||v>=n||finished[v]{return};finished[v]=true}
	println("ok")
}`, n))
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestWorkerGrowthSelect(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func wait(ready chan<- int,left,right <-chan int,out chan<- int,i int){
	ready<-i
	select{
	case <-left: out<-i
	case <-right: out<- -1
	}
}
func main(){
	const n=299
	ready:=make(chan int)
	left:=make(chan int)
	right:=make(chan int)
	out:=make(chan int)
	for i:=range n{go wait(ready,left,right,out,i)}
	for range n{<-ready}
	close(left)
	var seen [n]bool
	for range n{v:=<-out;if v<0||v>=n||seen[v]{return};seen[v]=true}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

// Hold an independently mapped owner on every suspended stack. The
// worker table has to remain live through cancellation, including
// selections queued before a later block was allocated.
func TestWorkerGrowthRelease(t *testing.T) {
	const prelude = `package main
type page [2048]int
//go:noinline
func cell(i int)*page{p:=new(page);p[0]=i;return p}
func wait(ready chan<- int, a,b <-chan int,i int){
	p:=cell(i)
	ready<-p[0]
	select {
	case <-a: p[0]++
	case <-b: p[0]--
	}
	println("late")
}
func main(){
	ready:=make(chan int)
	a:=make(chan int)
	b:=make(chan int)
	for i:=range 64{go wait(ready,a,b,i)}
	for range 64{<-ready}
	for i:=range 193{go wait(ready,a,b,i)}
	for range 193{<-ready}
`
	for _, tc := range []struct {
		name, body, want string
		code             int
	}{
		{"cancel", `println("pass")`, "pass\n", 0},
		{"deadlock", `<-ready`, "fatal error: all goroutines are asleep - deadlock!\n", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireWorkerTrace(t)
			dir := setup(t)
			write(t, dir, "main.go", prelude+tc.body+"}")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				trace := filepath.Join(dir, "trace")
				out, err := testenv.Command(t, "strace", "-qq", "-e", "trace=mmap,munmap,write", "-o", trace, filepath.Join(dir, "app")).CombinedOutput()
				code := 0
				if e, ok := err.(*exec.ExitError); ok {
					code = e.ExitCode()
				} else if err != nil {
					t.Fatal(err)
				}
				if code != tc.code || string(out) != tc.want {
					t.Fatalf("%v: exit %d, output %q", flags, code, out)
				}
				// Main, 257 workers, 257 payloads, and three table
				// blocks starting at indices 64, 128 and 256.
				events := workerMappingEvents(t, trace)
				n := 0
				for _, event := range events {
					if !strings.HasPrefix(event, "-") && event != "write" {
						n++
					}
				}
				if n != 518 || events[len(events)-1] != "-A" {
					t.Fatalf("acquired %d mappings, want 518, main stack last", n)
				}
			}
		})
	}
}
