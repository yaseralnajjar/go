// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"path/filepath"
	"testing"
)

// The count changes position in the forwarding package. It is neither
// the receiver nor the first ordinary argument of the worker.
func TestInputDispatch(t *testing.T) {
	requireWorkerTrace(t)
	for _, tc := range []struct {
		name           string
		count, helpers int
	}{
		{"negative", -1, 0},
		{"empty", 0, 0},
		{"below", 1<<20 - 1, 0},
		{"threshold", 1 << 20, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
type Seed int
func (s Seed) Sum(n int)int{
 v:=int(s)
 for i:=range n{v+=i}
 return v
}`)
			write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Result(n,seed int)int{return leaf.Seed(seed).Sum(n)}`)
			write(t, dir, "main.go", fmt.Sprintf(`package main
import "example.org/check/mid"
func run(c chan<-int,x,n int){
 x=mid.Result(n,x)
 println("worker")
 c<-x
}
func main(){
 c:=make(chan int)
 for i:=range 4{go run(c,i,%d)}
 total:=0
 for range 4{v:= <-c;total+=v}
 if total==%d{println("pass")}
}`, tc.count, 2*max(0, tc.count)*(tc.count-1)+6))
			checkInputWorkers(t, dir, tc.helpers)
		})
	}
}

// The array is private to each worker. Staging a request must not copy,
// move, or prematurely release the backing allocation.
func TestInputLengths(t *testing.T) {
	requireWorkerTrace(t)
	for _, tc := range []struct {
		name, body      string
		n, sum, helpers int
	}{
		{"local range", `for i:=range b{x+=i}`, 1 << 20, 2 * (1 << 20) * (1<<20 - 1), 3},
		{"length", `for i:=range len(b){x+=i}`, 1 << 20, 2 * (1 << 20) * (1<<20 - 1), 3},
		{"counter", `for i:=0;i<len(b);i++{x+=i}`, 1 << 20, 2 * (1 << 20) * (1<<20 - 1), 3},
		{"scaled", `for range b{for j:=range 1024{x+=j}}`, 1024, 2 * 1024 * 1024 * 1023, 3},
		{"small", `for range b{for j:=range 1024{x+=j}}`, 1023, 2 * 1023 * 1024 * 1023, 0},
		{"unsigned", `for i:=range uint64(4){x+=int(i)};for i:=range n{x+=int(i)}`, 1 << 20, 24 + 2*(1<<20)*(1<<20-1), 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(`package main
func run(c chan<-int,x int,n uint64){
 b:=make([]byte,%d)
 %s
 println("worker")
 c<-x+len(b)
}
func main(){
 c:=make(chan int)
 for i:=range 4{go run(c,i,%d)}
 total:=0
 for range 4{v:= <-c;total+=v}
 if total==%d{println("pass")}
}`, tc.n, tc.body, tc.n, tc.sum+4*tc.n+6))
			checkInputWorkers(t, dir, tc.helpers)
		})
	}
}

func checkInputWorkers(t *testing.T, dir string, helpers int) {
	t.Helper()
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		app := filepath.Join(dir, "app")
		if got := traceWorkerBatch(t, app, "", 4); got != helpers {
			t.Fatalf("%v: ran %d helper jobs, want %d", flags, got, helpers)
		}
		if helpers != 0 {
			if got := traceWorkerBatch(t, app, "clone:error=EAGAIN:when=1+", 4); got != 0 {
				t.Fatalf("%v: ran %d helper jobs after failure", flags, got)
			}
		}
	}
}

// Keep the received object live through a conditional dispatch. Main
// wins the race to shut down after the worker publishes its first value.
func TestCancelInputDispatch(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	write(t, dir, "main.go", `package main
type block [2048]int
func run(in <-chan *block,out chan<- int){
 p:= <-in
 n:=p[0]
 out<-n
 for i:=range n{p[1]+=i}
 println("unexpected",p[1])
}
func main(){
 in:=make(chan *block,1)
 out:=make(chan int)
 p:=new(block)
 p[0]=1<<20
 in<-p
 go run(in,out)
 x:= <-out
 if x==1<<20{println("pass")}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "A 1 B write -1 -B -A", 16384)
	}
}
