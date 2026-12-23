// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"context"
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The bound is finite but far beyond the test deadline. Wait until all
// workers have entered their helpers. On main return, unwind
// both the active helper and its worker without resuming user code.
func TestQuantumCancellation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync/atomic"
var started atomic.Int64
func count(n int) int {
 p:=make([]int,8193)
 started.Add(1)
 for i:=range n{
  if i&1==0 {continue}
  p[0]+=i
 }
 return p[0]
}
func busy(c chan int,k int){
 p:=make([]int,16385)
 p[0]=k
 n:=count(1<<50)
 c<-p[0]+n
}
func main(){
 c:=make(chan int)
 for i:=range 4 {go busy(c,i)}
 for range 1<<50 {
  if started.Load()==4 {println("ok");return}
 }
}`)
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, n := range []string{"1", "2", "4", "8"} {
			t.Setenv("GOMAXPROCS", n)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			cmd := testenv.CommandContext(t, ctx, filepath.Join(dir, "app"))
			out, err := cmd.CombinedOutput()
			cancel()
			if err != nil {
				t.Fatalf("procs %s: %v", n, err)
			}
			stats, err := readLedger(bytes.NewReader(out), "ok\n", func(generation, uint64) {})
			if err != nil || stats.acquired != 8 || stats.released != 8 || stats.peakObjects != 8 {
				t.Fatalf("procs %s: %+v, %v", n, stats, err)
			}
		}
	}
}

// Leave a read pending while finite computations occupy a batch. The
// timer wakes main, which requests input. Delivering the byte must wake
// the blocked reader before the computations finish.
func TestQuantumIO(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("syscall"; "time")
func busy(c chan int) {
 s:=0
 for i:=0;i<1<<50;i++{s+=i}
 c<-s
}
func read(c chan int){
 b:=make([]byte,1)
 n,e:=syscall.Read(0,b)
 if n!=1||e!=nil{c<-0;return}
 c<-int(b[0])
}
func main(){
 c:=make(chan int)
 go read(c)
 for range 4{go busy(c)}
 time.Sleep(2*time.Millisecond)
 println("ready")
 println(<-c)
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, n := range []string{"1", "4"} {
			t.Setenv("GOMAXPROCS", n)
			stdout, tail := inputAfter(t, "ready\n", 42, filepath.Join(dir, "app"))
			if stdout != "" || tail != "42\n" {
				t.Fatalf("procs %s: stdout %q stderr %q", n, stdout, tail)
			}
		}
	}
}

func TestQuantumMain(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync/atomic"
var result atomic.Int64
func ready(c chan int){result.Store(42);c<-1}
func main(){
 c:=make(chan int)
 go ready(c)
 for range 1<<50{
  if result.Load()!=0{break}
 }
 println(result.Load())
 <-c
}`)
	t.Setenv("GOMAXPROCS", "1")
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		out, err := testenv.CommandContext(t, ctx, filepath.Join(dir, "app")).CombinedOutput()
		cancel()
		if err != nil || string(out) != "42\n" {
			t.Fatalf("%v: %v %q", flags, err, out)
		}
	}
}

// An intact caller-side guard cannot compensate for a missing park or
// the same continuation being suspended twice by one runtime entry.
func TestQuantumTransitions(t *testing.T) {
	const park = "own.state = state\n\townershipPark(_Grunnable)"
	for _, tc := range []struct{ name, replacement string }{
		{"missing park", "own.state = state"},
		{"duplicate park", park + "\n\townershipPark(_Grunnable)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func work(c chan int){
 sum:=0
 for i:=range 1<<24 { sum+=i }
 c<-sum
}
func main(){c:=make(chan int);go work(c);println(<-c)}`)
			overlay := runtimeSourceOverlay(t, "ownership_parallel_linux_amd64.go", [2]string{park, tc.replacement})
			if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "ownership: incomplete compute quantum suspension") {
				t.Fatalf("expected quantum suspension failure, got %v %s", err, out)
			}
		})
	}
}
