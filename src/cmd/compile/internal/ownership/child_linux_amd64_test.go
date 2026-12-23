// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"strconv"
	"testing"
)

func TestChildParallel(t *testing.T) {
	requireWorkerTrace(t)
	t.Run("forward", func(t *testing.T) { testChildParallel(t, "n", 28) })
	t.Run("snapshot", func(t *testing.T) { testChildParallel(t, "n+1", 36) })
}

func testChildParallel(t *testing.T, arg string, sum int) {
	t.Helper()
	dir := setup(t)
	write(t, dir, "main.go", parallelProgram+`
func child(c chan int,n int){c<-n}
func parent(c chan int,n int){
 sum:=0
 for j:=range iterations{sum+=j}
 if sum!=totalWork{return}
 println("worker")
 go child(c,`+arg+`)
}
func main(){
 c:=make(chan int)
 for i:=range 8{go parent(c,i)}
 total:=0
 for range 8{x:=<-c;total+=x}
 if total==`+strconv.Itoa(sum)+`{println("pass")}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		app := filepath.Join(dir, "app")
		if n := traceWorkerBatch(t, app, "", 8); n != 6 {
			t.Fatalf("got %d helper launches, want 6", n)
		}
		if n := traceWorkerBatch(t, app, "clone:error=EAGAIN:when=1+", 8); n != 0 {
			t.Fatalf("got %d helper launches after clone failed", n)
		}
	}
}

func TestChildCancel(t *testing.T) {
	const (
		direct = "A B 1 write -1 -B -A"
		one    = "A B -B stack3 1 write -1 -stack3 -A"
		two    = "A B -B stack3 -stack3 stack4 1 write -1 -stack4 -A"
	)
	for _, tc := range []struct{ name, launch, optimized, full string }{
		{"child", "go child(c,d)", direct, one},
		{"keep parent", "if len(c)>0{return};go child(c,d)", one, one},
		{"descendant", "go relay(c,d)", direct, two},
		{"branch", "if len(c)>0{go keep(c,d)}else{go child(c,d)}", one, one},
		{"skip", "if len(c)>0{go keep(c,d)};go child(c,d)", one, one},
		{"noinline", "go keep(c,d)", one, two},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type page [2049]int
func child(c chan int,d chan *page){
 p:=new(page)
 p[2048]=9
 c<-p[2048]
 d<-p
 println("late")
}
func relay(c chan int,d chan *page){go child(c,d)}
//go:noinline
func keep(c chan int,d chan *page){go child(c,d)}
func parent(c chan int,d chan *page){`+tc.launch+`}
func main(){
 c:=make(chan int)
 d:=make(chan *page)
 go parent(c,d)
 n:=<-c
 if n==9{println("pass")}
}`)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				want := tc.full
				if len(flags) == 1 {
					want = tc.optimized
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), want, 16392)
			}
		})
	}
}

// The sender blocks after publishing its result. Observe one private
// capture at main's write and an empty allocator on process exit.
func TestChildArgumentLifetime(t *testing.T) {
	for _, tc := range []struct {
		name, params, args string
		cells, pages       int
	}{
		{"inline", "a,b int", "n,n+1", 0, 0},
		{"cell", "a,b,d int", "n,n+1,n+2", 1, 0},
		{"page", "a,b,d,e,f,g,h,i,j,k,l int", "n,n+1,n+2,n+3,n+4,n+5,n+6,n+7,n+8,n+9,n+10", 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func child(c chan int,`+tc.params+`){c<-a+b;<-c}
func parent(c chan int,n int){go child(c,`+tc.args+`)}
func main(){c:=make(chan int);go parent(c,21);x:=<-c;if x==43{println("pass")}}`)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				checkWorkerPools(t, filepath.Join(dir, "app"), tc.cells, tc.pages)
			}
		})
	}
}

func TestChildRecordLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Record struct {Head int; Body [2][5]int}
func child(c chan int, r Record) {c<-r.Head+r.Body[1][4];<-c}
func parent(c chan int,r Record){go child(c,r)}
func main(){
 c:=make(chan int)
 r:=Record{21,[2][5]int{1:{4:22}}}
 go parent(c,r)
 if <-c==43{println("pass")}
}`)
	// Eleven leaves occupy two inline words and nine private words.
	// The latter still belong to the blocked worker when main returns.
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		checkWorkerPools(t, filepath.Join(dir, "app"), 0, 1)
	}
}
