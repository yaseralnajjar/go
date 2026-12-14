// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const parallelProgram = `package main
const iterations = 1 << 20
const totalWork = iterations*(iterations-1)/2
`

func TestParallelWorkers(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"reuse", `func compute(c chan int,n int){
	for i:=range iterations { n+=i }
	c<-n
}
func main(){
	c:=make(chan int)
	for i:=range 9{go compute(c,i)}
	total:=0
	for range 9 { x:=<-c;total+=x }
	if total==9*totalWork+36 {println("pass")}
}`},
		{"early", `func compute(c chan int,n int){
	for i:=range iterations { n+=i }
	if n&1!=0{return}
	c<-n
}
func main(){
	c:=make(chan int,1)
	for i:=range 4{go compute(c,i)}
	x:=<-c
	y:=<-c
	if x+y==2*totalWork+2 {println("pass")}
}`},
		{"pointer", `type page [2048]int
func compute(c chan *page,n int){
	p:=new(page)
	for i:=range iterations { n+=i }
	p[2047]=n
	c<-p
}
func main(){
	c:=make(chan *page,2)
	for i:=range 8 {go compute(c,i)}
	sum:=0
	for range 8 {p:=<-c;sum+=p[2047]}
	if sum==8*totalWork+28 {println("pass")}
}`},
		{"cancel", `func compute(c chan int,n int){
	b:=make([]byte,8193)
	b[8192]=byte(n)
	s:=string(b)
	for i:=range iterations { n+=i }
	c<-n
	c<-len(s)
}
func main(){
	c:=make(chan int)
	for i:=range 2{go compute(c,i)}
	x:=<-c
	if x==totalWork || x==totalWork+1 {println("pass")}
}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", parallelProgram+tc.code)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestParallelWorkerTransition(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	write(t, dir, "main.go", parallelProgram+`func compute(c chan int,n int){
	for i:=range iterations{n+=i}
	if n&1!=0 {println("secondary")}
	if cap(c)==1 && n&1!=0{println("scheduler")}
	c<-n
}
func main(){
	c:=make(chan int,1)
	for i:=range 2{go compute(c,i)}
	x:=<-c
	y:=<-c
	if x+y==2*totalWork+1{println("pass")}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		trace := filepath.Join(dir, "trace")
		app := filepath.Join(dir, "app")
		if out, err := testenv.Command(t, "strace", "-f", "-qq", "-e", "trace=clone,exit,exit_group,write", "-o", trace, app).CombinedOutput(); err != nil || string(out) != "secondary\nscheduler\npass\n" {
			t.Fatalf("run: %v %q", err, out)
		}
		// If Linux cannot allocate a thread, the already prepared G
		// must run exactly once on the scheduler's M.
		if out, err := testenv.Command(t, "strace", "-qq", "-o", os.DevNull, "-e", "inject=clone:error=EAGAIN", app).CombinedOutput(); err != nil || string(out) != "secondary\nscheduler\npass\n" {
			t.Fatalf("clone failure: %v %q", err, out)
		}
		b, err := os.ReadFile(trace)
		if err != nil {
			t.Fatal(err)
		}
		var parent, child, before, after string
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Fields(line)
			if len(f) < 2 {
				continue
			}
			switch {
			case strings.HasPrefix(f[1], "clone("):
				parent = f[0]
			case strings.HasPrefix(f[1], "exit("):
				child = f[0]
			case strings.Contains(line, "secondary"):
				before = f[0]
			case strings.Contains(line, "scheduler"):
				after = f[0]
			}
		}
		if child == "" || parent == "" || child == parent || before != child || after != parent {
			t.Fatalf("worker did not return to the scheduler before querying the channel:\n%s", b)
		}
	}
}

// An allocation made by the secondary M must be released on the main
// thread after a channel transfer, even when the second send is cancelled.
func TestParallelWorkerRelease(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	for _, receive := range []string{"", "y:=<-c;if y[2048]!=totalWork+1{return}"} {
		write(t, dir, "main.go", parallelProgram+`type block [2049]int
func compute(c chan *block,n int){
	p:=new(block)
	for i:=range iterations{n+=i}
	p[2048]=n
	c<-p
}
func main(){
	c:=make(chan *block)
	for i:=range 2{go compute(c,i)}
	x:=<-c
	if x[2048]!=totalWork{return}
	`+receive+`
	println("pass")
}`)
		if out, err := build(t, dir, "-ownership"); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		path := filepath.Join(t.TempDir(), "events")
		if out, err := testenv.Command(t, "strace", "-ff", "-qq", "-e", "trace=mmap,munmap,clone,exit,exit_group", "-o", path, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "pass\n" {
			t.Fatalf("run: %v %q", err, out)
		}
		files, err := filepath.Glob(path + ".*")
		if err != nil || len(files) != 2 {
			t.Fatalf("traces: %v %q", err, files)
		}
		var child, parent string
		for _, file := range files {
			b, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(b), "exit_group(") {
				parent = string(b)
			} else {
				child = string(b)
			}
		}
		if strings.Count(child, "mmap(NULL, 16392,") != 1 || strings.Count(parent, "mmap(NULL, 16392,") != 1 || strings.Count(parent, ", 16392)") != 2 || strings.Contains(child, "munmap(") {
			t.Fatalf("allocation or release count mismatch\nparent:\n%s\nchild:\n%s", parent, child)
		}
	}
}

func TestParallelWorkerAfterQuery(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	write(t, dir, "main.go", parallelProgram+`func compute(c chan int,n int){
		if cap(c)!=1{return};println("checked")
		for i:=range iterations {n+=i}
		c<-n
	}
	func main(){
		c:=make(chan int,1)
		for i:=range 2{go compute(c,i)}
		x:=<-c
		y:=<-c
		if x+y==2*totalWork+1{println("pass")}
	}`)
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	trace := filepath.Join(dir, "trace")
	if out, err := testenv.Command(t, "strace", "-qq", "-e", "trace=clone,write", "-o", trace, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "checked\nchecked\npass\n" {
		t.Fatalf("run: %v %q", err, out)
	}
	b, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	before, after, ok := strings.Cut(string(b), "clone(")
	if !ok || strings.Count(before, "checked") != 2 || strings.Contains(after, "clone(") {
		t.Fatalf("want one helper after both queries: %s", b)
	}
}

func requireWorkerTrace(t *testing.T) {
	t.Helper()
	testenv.MustHaveExecPath(t, "strace")
	if out, err := testenv.Command(t, "strace", "-qq", "-o", os.DevNull, "true").CombinedOutput(); err != nil {
		t.Skipf("strace unavailable: %v %s", err, out)
	}
}

// A thread creation failure can leave earlier helpers running. All of
// them must exit before their stack slots are reused. Pending launches
// return to the scheduler in queue order, including the failed one.
func TestParallelBatch(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	write(t, dir, "main.go", parallelProgram+`type page [2049]int
func work(c chan *page, i int){
	p:=new(page)
	for j:=range iterations{i+=j}
	p[2048]=i
	c<-p
}
func main(){
	c:=make(chan *page)
	for i:=range 12{go work(c,i)}
	for i:=range 12{
		p:=<-c
		if p[2048]!=i+totalWork{return}
	}
	println("pass")
}`)
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	app := filepath.Join(dir, "app")
	for _, tc := range []struct{ name, inject string }{
		{"all", ""},
		{"second", "2"},
		{"third", "3"},
		{"later", "5"},
		{"every", "1+"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "events")
			args := []string{"-ff", "-qq", "-e", "trace=mmap,munmap,clone,exit,exit_group", "-o", path}
			if tc.inject != "" {
				args = append(args, "-e", "inject=clone:error=EAGAIN:when="+tc.inject)
			}
			out, err := testenv.Command(t, "strace", append(args, app)...).CombinedOutput()
			if err != nil || string(out) != "pass\n" {
				t.Fatalf("execution: %v %s", err, out)
			}
			files, err := filepath.Glob(path + ".*")
			if err != nil {
				t.Fatal(err)
			}
			var parent string
			for _, file := range files {
				b, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				s := string(b)
				if strings.Contains(s, "exit_group(") {
					parent = s
				} else if strings.Count(s, "mmap(NULL, 16392,") != 1 || strings.Contains(s, "munmap(") || !strings.Contains(s, "exit(0)") {
					t.Fatalf("unexpected helper lifetime: %s", s)
				}
			}
			failed := strings.Count(parent, "EAGAIN")
			if tc.inject == "" && len(files) != 10 || tc.inject == "1+" && len(files) != 1 || (tc.inject == "") != (failed == 0) ||
				strings.Count(parent, "clone(") != len(files)-1+failed ||
				strings.Count(parent, "mmap(NULL, 16392,")+len(files)-1 != 12 || strings.Count(parent, ", 16392)") != 12 {
				t.Fatalf("%d traces, unexpected allocation or thread count: %s", len(files), parent)
			}
		})
	}
}

// A buffered receive need not park. Check the parallel computation using
// the thread that performs each write, separately from the final sum.
func TestParallelAfterReceive(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	write(t, dir, "main.go", parallelProgram+`type block [2048]int
func compute(in chan *block,out chan int){
 p:=<-in
 n:=p[2047]
 for i:=range iterations{n+=i}
 p[2047]=n
 println("worker")
 out<-p[2047]
}
func main(){
 in:=make(chan *block,4)
 out:=make(chan int)
 for i:=range 4{p:=new(block);p[2047]=i;in<-p}
 for range 4 {go compute(in,out)}
 sum:=0
 for range 4{v:=<-out;sum+=v}
 if sum==4*totalWork+6{println("pass")}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		app := filepath.Join(dir, "app")
		for _, tc := range []struct {
			inject  string
			threads int
		}{{"", 4}, {"clone:error=EAGAIN", 1}, {"clone:error=EAGAIN:when=2", 2}, {"clone:error=EAGAIN:when=3", 3}} {
			trace := filepath.Join(t.TempDir(), "trace")
			args := []string{"-ff", "-qq", "-e", "trace=clone,write", "-o", trace}
			if tc.inject != "" {
				args = append(args, "-e", "inject="+tc.inject)
			}
			if out, err := testenv.Command(t, "strace", append(args, app)...).CombinedOutput(); err != nil || string(out) != strings.Repeat("worker\n", 4)+"pass\n" {
				t.Fatalf("%s: %v %q", tc.inject, err, out)
			}
			files, err := filepath.Glob(trace + ".*")
			if err != nil {
				t.Fatal(err)
			}
			writers := 0
			for _, file := range files {
				b, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(b), "worker") {
					writers++
				}
			}
			if writers != tc.threads {
				t.Fatalf("%s: %d threads did work, want %d", tc.inject, writers, tc.threads)
			}
		}
	}
}

// The worker has received an owner and made main runnable. Main exits
// before the loop is dispatched. Only the cancellation edge may run.
func TestCancelQueuedCompute(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	write(t, dir, "main.go", parallelProgram+`type block [2048]int
func compute(in chan *block,out chan int){
 p:=<-in
 out<-p[0]
 n:=0
 for i:=range iterations{n+=i}
 if p[0]+n>0{println("unexpected")}
}
func main(){
 in:=make(chan *block,1)
 out:=make(chan int)
 p:=new(block)
 p[0]=3
 in<-p
 go compute(in,out)
 x:=<-out
 if x==3{println("pass")}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "A 1 B write -1 -B -A", 16384)
	}
}
