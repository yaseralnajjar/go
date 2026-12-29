// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/testenv"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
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

// Main is already waiting on c. Neither sender can use its ring,
// so the length is zero until the scheduler has joined both threads.
func TestParallelWorkerTransition(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	write(t, dir, "main.go", parallelProgram+`func compute(c chan int,n int){
	for i:=range iterations{n+=i}
	if n&1!=0 {println("secondary")}
	if n&1!=0 && cap(c)==1 && len(c)==0{println("checked")}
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
		if out, err := testenv.Command(t, "strace", "-f", "-qq", "-e", "trace=clone,exit,exit_group,write", "-o", trace, app).CombinedOutput(); err != nil || string(out) != "secondary\nchecked\npass\n" {
			t.Fatalf("run: %v %q", err, out)
		}
		// If Linux cannot allocate a thread, the already prepared G
		// must run exactly once on the scheduler's M.
		if out, err := testenv.Command(t, "strace", "-qq", "-o", os.DevNull, "-e", "inject=clone:error=EAGAIN", app).CombinedOutput(); err != nil || string(out) != "secondary\nchecked\npass\n" {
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
			case strings.Contains(line, "checked"):
				after = f[0]
			}
		}
		if child == "" || parent == "" || child == parent || before != child || after != child {
			t.Fatalf("worker left its helper during an uncontended channel query:\n%s", b)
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
	// Thread counts and injected clone failures refer to a full batch.
	// Do not inherit the test runner's processor limit or affinity default.
	t.Setenv("GOMAXPROCS", "4")
	testenv.MustHaveExecPath(t, "strace")
	if out, err := testenv.Command(t, "strace", "-qq", "-o", os.DevNull, "true").CombinedOutput(); err != nil {
		t.Skipf("strace unavailable: %v %s", err, out)
	}
}

// A thread creation failure can leave earlier helpers running. All of
// them must complete their jobs before reassignment. Pending launches
// return to the scheduler in queue order, including the failed one.
func TestParallelBatch(t *testing.T) {
	for _, tc := range []struct{ workers, procs int }{{12, 4}, {24, 12}, {260, 4}} {
		t.Run(fmt.Sprint(tc.workers), func(t *testing.T) { checkParallelBatch(t, tc.workers, tc.procs) })
	}
}

func checkParallelBatch(t *testing.T, workers, procs int) {
	t.Helper()
	requireWorkerTrace(t)
	t.Setenv("GOMAXPROCS", strconv.Itoa(procs))
	dir := setup(t)
	write(t, dir, "main.go", fmt.Sprintf(parallelProgram+`type page [2049]int
func work(c chan *page, i int){
	p:=new(page)
	for j:=range iterations{i+=j}
	p[2048]=i
	c<-p
}
func main(){
	c:=make(chan *page)
	for i:=range %d{go work(c,i)}
	for i:=range %d{
		p:=<-c
		if p[2048]!=i+totalWork{return}
	}
	println("pass")
}`, workers, workers))
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	app := filepath.Join(dir, "app")
	for _, tc := range []struct{ name, inject string }{
		{"all", ""},
		{"second", "2"},
		{"last", strconv.Itoa(procs - 1)},
		{"remaining", "2+"},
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
			helperJobs := 0
			for _, file := range files {
				b, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				s := string(b)
				if strings.Contains(s, "exit_group(") {
					parent = s
					continue
				}
				jobs := strings.Count(s, "mmap(NULL, 16392,")
				if jobs == 0 || tc.inject == "" && jobs != workers/procs || strings.Contains(s, "munmap(") || !strings.Contains(s, "exit(0)") {
					t.Fatalf("unexpected helper lifetime: %s", s)
				}
				helperJobs += jobs
			}
			failed := strings.Count(parent, "EAGAIN")
			// Even permanent failure must cause only logarithmically many
			// attempts during these batches. A transient failure must still
			// allow the whole pool to start on the next dispatch.
			if failed > 9 {
				t.Fatalf("%d failed starts for %d jobs", failed, workers)
			}
			want := procs
			switch tc.inject {
			case "1+":
				want = 1
			case "2+":
				want = 2
			}
			if len(files) != want || (tc.inject == "") != (failed == 0) ||
				strings.Count(parent, "clone(") != len(files)-1+failed ||
				strings.Count(parent, "mmap(NULL, 16392,")+helperJobs != workers || strings.Count(parent, ", 16392)") != workers {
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
	checkFourWorkers(t, dir)
}

// Report which threads process the four private payloads before any
// blocking send. Also check partial helper startup and serial execution.
func TestParallelLaunchOwners(t *testing.T) {
	requireWorkerTrace(t)
	checkFourWorkers(t, launchBatch(t))
}

func launchBatch(t *testing.T) string {
	t.Helper()
	dir := setup(t)
	data, err := os.ReadFile(filepath.Join("testdata", "bench", "launchbatch", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	src := strings.Replace(string(data), "out <- p", `println("worker")
 out <- p`, 1)
	src = strings.Replace(src, `println("ok")`, `println("pass")`, 1)
	write(t, dir, "main.go", src)
	return dir
}

// A job acknowledgment returns the worker G. Only a kernel join
// returns the thread stack. Check the address and size of every
// mapping at each generation boundary, including failed starts.
func TestComputeThreadLifetime(t *testing.T) {
	requireWorkerTrace(t)
	t.Setenv("GOMAXPROCS", "12")
	dir := setup(t)
	const batch = `
	for i:=range 12{go work(c,i)}
	sum=0
	for range 12{v:=<-c;sum+=v}
	if sum!=12*totalWork+66{return}
	println("pass")
`
	const generations = 3
	write(t, dir, "main.go", parallelProgram+`
func work(c chan int,i int){
	for j:=range iterations{i+=j}
	c<-i
}
func main(){
	c:=make(chan int,12)
	var sum int
`+strings.Repeat(batch, generations)+"}")
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		for _, fail := range []bool{false, true} {
			trace := filepath.Join(t.TempDir(), "events")
			args := []string{"-qq", "-e", "trace=mmap,munmap,write", "-o", trace}
			if fail {
				// Four inline threads start. All subsequent attempts
				// fail after the scheduler has allocated a new slot.
				args = append(args, "-e", "inject=clone:error=EAGAIN:when=5+")
			}
			out, err := testenv.Command(t, "strace", append(args, filepath.Join(dir, "app"))...).CombinedOutput()
			if err != nil || string(out) != strings.Repeat("pass\n", generations) {
				t.Fatalf("%v failure=%t: %v %s", flags, fail, err, out)
			}
			events := workerMappingEvents(t, trace)
			live, checkpoints := 0, 0
			for _, event := range events {
				switch {
				case event == "write":
					checkpoints++
					if live != 1 {
						t.Fatalf("generation %d: want only main stack live, got %d: %v", checkpoints, live, events)
					}
				case strings.HasPrefix(event, "-"):
					live--
				default:
					live++
				}
			}
			if checkpoints != generations {
				t.Fatalf("missing generation markers: %v", events)
			}
		}
	}
}

func TestComputeLimit(t *testing.T) {
	requireWorkerTrace(t)
	dir := launchBatch(t)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		for _, tc := range []struct {
			n       string
			threads int
		}{
			{"1", 1}, {"2", 2}, {"+03", 3}, {"4", 4}, {"2147483647", 4},
			{"", min(runtime.NumCPU(), 4)}, {"0", 1}, {"-2", 1}, {"2x", 1}, {"2147483648", 1},
		} {
			t.Run(tc.n, func(t *testing.T) {
				t.Setenv("GOMAXPROCS", tc.n)
				// An empty value uses real CPU affinity. With other settings,
				// force the query to fail so only a valid override can add helpers.
				trace := filepath.Join(t.TempDir(), "log")
				args := []string{"-qq", "-o", trace, "-e", "trace=clone,sched_getaffinity"}
				if tc.n != "" {
					args = append(args, "-e", "inject=sched_getaffinity:error=EPERM")
				}
				cmd := testenv.Command(t, "strace", append(args, filepath.Join(dir, "app"))...)
				if out, err := cmd.CombinedOutput(); err != nil || string(out) != strings.Repeat("worker\n", 4)+"pass\n" {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				log, err := os.ReadFile(trace)
				if err != nil {
					t.Fatal(err)
				}
				wantQuery := tc.n == "" || tc.threads == 1 && tc.n != "1"
				if strings.Contains(string(log), "sched_getaffinity(") != wantQuery {
					t.Fatalf("%v: expected affinity query %t: %s", flags, wantQuery, log)
				}
				if got := 1 + strings.Count(string(log), "clone("); got != tc.threads {
					t.Fatalf("%v: got %d threads, want %d: %s", flags, got, tc.threads, log)
				}
			})
		}
	}
}

func TestComputeLimitContract(t *testing.T) {
	const file = "ownership_handoff_linux_amd64.go"
	const call = "helpers := ownershipComputeLimit(envp)"
	for _, tc := range []struct{ name, code, want string }{
		{"missing", "helpers := uint(ownershipInlineThreads - 1)", "missing process table operation runtime.ownershipComputeLimit"},
		{"twice", call + "\n ownershipComputeLimit(envp)", "unexpected process table operation runtime.ownershipComputeLimit"},
		{"storage", "ownershipAffinity[0]=0\n" + call, "references private CPU affinity storage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := launchBatch(t)
			overlay := runtimeSourceOverlay(t, file, [2]string{call, tc.code})
			if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, tc.want) {
				t.Fatalf("expected %q: %v %s", tc.want, err, out)
			}
		})
	}
}

func checkFourWorkers(t *testing.T, dir string) {
	t.Helper()
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		app := filepath.Join(dir, "app")
		for _, tc := range []struct {
			inject  string
			threads int
		}{{"", 4}, {"clone:error=EAGAIN", 1}, {"clone:error=EAGAIN:when=2", 2}, {"clone:error=EAGAIN:when=3", 3}} {
			if helpers := traceWorkerBatch(t, app, tc.inject, 4); helpers != tc.threads-1 {
				t.Fatalf("%s: %d helpers did work, want %d", tc.inject, helpers, tc.threads-1)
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

// A helper may run several jobs before shutdown. The scheduler's thread
// handles its own jobs and any that could not start on another thread.
func traceWorkerBatch(t *testing.T, app, inject string, jobs int) int {
	t.Helper()
	trace := filepath.Join(t.TempDir(), "trace")
	args := []string{"-ff", "-qq", "-e", "trace=clone,write,exit,exit_group", "-o", trace}
	if inject != "" {
		args = append(args, "-e", "inject="+inject)
	}
	if out, err := testenv.Command(t, "strace", append(args, app)...).CombinedOutput(); err != nil || string(out) != strings.Repeat("worker\n", jobs)+"pass\n" {
		t.Fatalf("%s: %v %q", inject, err, out)
	}
	files, err := filepath.Glob(trace + ".*")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) > 4 {
		t.Fatalf("created %d helpers for %d jobs", len(files)-1, jobs)
	}
	primary, helpers := 0, 0
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		writes := strings.Count(string(b), "worker")
		if strings.Contains(string(b), "pass") {
			primary += writes
		} else {
			if writes == 0 || !strings.Contains(string(b), "exit(0)") {
				t.Fatalf("helper never ran or did not stop cleanly: %s", b)
			}
			if inject == "" && jobs == 8 && writes != 2 {
				t.Fatalf("helper ran %d jobs, want two", writes)
			}
			helpers += writes
		}
	}
	if primary == 0 || primary+helpers != jobs {
		t.Fatalf("%s: primary %d, helpers %d, want %d jobs", inject, primary, helpers, jobs)
	}
	return helpers
}

const computeHelper = `
func crunch(n int) int {
	for i:=range iterations{n+=i}
	return n
}
`

// Two consecutive waves reuse the same four Gs. Each worker can own
// only one input at a time. A second compute dispatch must consume a
// new message, even when a previous attempt to start a helper failed.
func TestParallelChannelRange(t *testing.T) {
	requireWorkerTrace(t)
	const program = `type block [2048]int
func work(in <-chan *block, out chan<- int) {
    sum:=0
    for p:=range in {
        n:=p[2047]
        for i:=range iterations{n+=i}
        p[0]=n
        println("worker")
        sum+=p[0]
    }
    out<-sum
}
func main(){
    in:=make(chan *block,8)
    out:=make(chan int)
    for range 4 {go work(in,out)}
    for i:=range 8 {p:=new(block);p[2047]=i;in<-p}
    close(in)
    sum:=0
    for range 4 {v:=<-out;sum+=v}
    if sum==8*totalWork+28 {println("pass")}
}`
	for _, tc := range []struct{ name, source string }{
		{"counted receive", strings.Replace(program, "for p:=range in {", "for range 2 {p,ok:=<-in;if !ok{return}", 1)},
		{"conditional receive", strings.Replace(program, "for p:=range in {", "for i:=range 3 {if i==1{continue};p,ok:=<-in;if !ok{return}", 1)},
		{"loop", program},
		{"call", strings.Replace(program, "for i:=range iterations{n+=i}", "n=crunch(n)", 1) + computeHelper},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", parallelProgram+tc.source)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build: %v %s", err, out)
				}
				app := filepath.Join(dir, "app")
				for _, inject := range []string{"", "clone:error=EAGAIN", "clone:error=EAGAIN:when=1", "clone:error=EAGAIN:when=3"} {
					helpers := traceWorkerBatch(t, app, inject, 8)
					if inject == "" && helpers != 6 || inject == "clone:error=EAGAIN" && helpers != 0 || strings.Contains(inject, "when") && (helpers == 0 || helpers >= 6) {
						t.Fatalf("%s: got %d helpers", inject, helpers)
					}
				}
			}
		})
	}
}

// At the second dispatch the first message has already been released.
// Returning from main must cancel the new continuation and release
// precisely the second message without executing another loop iteration.
func TestCancelRepeatedCompute(t *testing.T) {
	requireWorkerTrace(t)
	const program = `type block [2048]int
func work(in <-chan *block,out chan<- int){
    for p:=range in{
        out<-p[0]
        n:=p[0]
        for i:=range iterations{n+=i}
        if n!=totalWork+1 {println("unexpected")}
    }
}
func main(){
    in:=make(chan *block,2)
    out:=make(chan int)
    for i:=range 2{p:=new(block);p[0]=i+1;in<-p}
    close(in)
    go work(in,out)
    a:=<-out
    b:=<-out
    if a==1&&b==2{println("pass")}
}`
	for _, tc := range []struct{ name, source string }{
		{"counted receive", strings.Replace(program, "for p:=range in{", "for range 2{p,ok:=<-in;if !ok{return}", 1)},
		{"loop", program},
		{"call", strings.Replace(program, "for i:=range iterations{n+=i}", "n=crunch(n)", 1) + computeHelper},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", parallelProgram+tc.source)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build: %v %s", err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "A 1 2 B -1 write -2 -B -A", 16384, 16384)
			}
		})
	}
}

func TestParallelHelperLaunch(t *testing.T) {
	requireWorkerTrace(t)
	const program = `func work(out chan<- int,n int) {
	n=crunch(n)
	println("worker")
	out<-n
}
func main(){
	out:=make(chan int)
	for i:=range 4 {go work(out,i)}
	sum:=0
	for range 4 {v:=<-out;sum+=v}
	if sum==4*totalWork+6 {println("pass")}
}`
	for _, tc := range []struct {
		name, source string
		helpers      int
	}{
		{"before", parallelProgram + computeHelper + program, 3},
		{"after", parallelProgram + program + computeHelper, 3},
		{"counted", parallelProgram + program + strings.Replace(computeHelper, "i:=range iterations", "i:=0;i<iterations;i++", 1), 3},
		{"small", strings.Replace(parallelProgram, "1 << 20", "(1 << 20)-1", 1) + program + computeHelper, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", tc.source)
			if out, err := build(t, dir, "-ownership"); err != nil {
				t.Fatalf("build: %v %s", err, out)
			}
			if got := traceWorkerBatch(t, filepath.Join(dir, "app"), "", 4); got != tc.helpers {
				t.Fatalf("got %d helpers, want %d", got, tc.helpers)
			}
		})
	}
}

// Both phases follow explicit exchanges. A call that returns a scalar
// and a standalone call must resume the same live owner without
// duplicating either channel transfer.
func TestParallelWorkerPhases(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	write(t, dir, "main.go", parallelProgram+computeHelper+`
type page [2048]int
func update(p *page) {
	n:=p[0]
	for i:=range iterations {n+=i}
	p[0]=n
}
func work(in chan *page,out chan int) {
	p:=<-in
	n:=crunch(p[0])
	println("worker")
	out<-n
	p[0]=n
	update(p)
	println("worker")
	out<-p[0]
}
func main(){
	in:=make(chan *page,4)
	out:=make(chan int,8)
	for i:=range 4 {p:=new(page);p[0]=i;in<-p}
	for range 4 {go work(in,out)}
	total:=0
	for range 8 {n:=<-out;total+=n}
	if total==12*totalWork+12 {println("pass")}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		if jobs := traceWorkerBatch(t, filepath.Join(dir, "app"), "", 8); jobs != 6 {
			t.Fatalf("got %d helper jobs, want 6", jobs)
		}
	}
}

// Each worker prints the same identifier several times per line. Check
// complete lines without depending on which worker acquired the lock first.
func TestParallelOutput(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", parallelProgram+`
func work(c chan int,id int) {
 n:=0
 for i:=range iterations{n+=i}
 for i:=range 64{println(id, i, id, n==totalWork, id)}
 c<-id
}
func main(){
 c:=make(chan int)
 for i:=range 8{go work(c,i)}
 for range 8{<-c}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		for range 3 {
			want := make(map[string]bool)
			for id := range 8 {
				for i := range 64 {
					want[fmt.Sprintln(id, i, id, true, id)] = true
				}
			}
			out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
			if err != nil {
				t.Fatalf("run %v: %v", flags, err)
			}
			for line := range strings.Lines(string(out)) {
				if !want[line] {
					t.Fatalf("unexpected or repeated line %q", line)
				}
				delete(want, line)
			}
			if len(want) != 0 {
				t.Fatalf("missing %d lines", len(want))
			}
		}
	}
}

// A waiter can miss the publication between its compare-and-swap and
// kernel entry. Delay both sides of the handoff. Every private wake must
// correspond to a marked wait at the same address. A wait may retry when
// interrupted, so its count is only an upper bound on wakes.
func TestParallelNotifications(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	src, err := filepath.Abs("testdata/bench/helperbatch/main.go")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := build(t, dir, "-ownership", src); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	for _, tc := range []struct{ name, delay string }{{"reuse", ""}, {"racing", "200us"}} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "events")
			args := []string{"-ff", "-qq", "-e", "trace=futex", "-o", path}
			if tc.delay != "" {
				args = append(args, "-e", "inject=futex:delay_enter="+tc.delay)
			}
			out, err := testenv.Command(t, "strace", append(args, filepath.Join(dir, "app"))...).CombinedOutput()
			if err != nil || string(out) != "ok\n" {
				t.Fatalf("run: %v %q", err, out)
			}
			files, err := filepath.Glob(path + ".*")
			if err != nil || len(files) != 4 {
				t.Fatalf("traces: %v %q", err, files)
			}
			waits, wakes := make(map[string]int), make(map[string]int)
			for _, file := range files {
				data, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				for line := range strings.Lines(string(data)) {
					fields := strings.Fields(line)
					if len(fields) < 3 || !strings.HasPrefix(line, "futex(") {
						continue
					}
					addr := fields[0]
					switch fields[1] {
					case "FUTEX_WAIT_PRIVATE,":
						value, err := strconv.ParseUint(strings.TrimSuffix(fields[2], ","), 0, 32)
						if err != nil || value&(1<<31) == 0 {
							t.Fatalf("unmarked wait: %s", line)
						}
						waits[addr]++
					case "FUTEX_WAKE_PRIVATE,":
						wakes[addr]++
					}
				}
			}
			for addr, n := range wakes {
				if waits[addr] < n {
					t.Fatalf("%s: %d wakes for %d waits", addr, n, waits[addr])
				}
			}
		})
	}
}

// The innermost operation crosses two package boundaries. Neither loop
// reaches the dispatch threshold on its own. Check the actual threads
// that executed the workers and retry with no helper threads available.
func TestParallelImportedWork(t *testing.T) {
	requireWorkerTrace(t)
	for _, tc := range []struct {
		name           string
		trips, helpers int
	}{
		{"below", 1023, 0},
		{"threshold", 1024, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
func sum(n int)int {for j:=range 1024{n+=j};return n}
func Sum(n int)int{return sum(n)}`)
			write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Add(n int)int{return leaf.Sum(n)}`)
			write(t, dir, "main.go", fmt.Sprintf(`package main
import "example.org/check/mid"
const trips=%d
func work(out chan<- int,n int){
 for range trips {n=mid.Add(n)}
 println("worker")
 out<-n
}
func main(){
 out:=make(chan int)
 for i:=range 4 {go work(out,i)}
 sum:=0
 for range 4{v:=<-out;sum+=v}
 if sum==4*trips*(1024*1023/2)+6{println("pass")}
}`, tc.trips))
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				app := filepath.Join(dir, "app")
				if got := traceWorkerBatch(t, app, "", 4); got != tc.helpers {
					t.Fatalf("%v: got %d helper jobs, want %d", flags, got, tc.helpers)
				}
				if tc.helpers != 0 {
					if got := traceWorkerBatch(t, app, "clone:error=EAGAIN:when=1+", 4); got != 0 {
						t.Fatalf("%v: got %d helper jobs after failed clone", flags, got)
					}
				}
			}
		})
	}
}

// A worker may resume on the scheduler M after a poll in its own loop
// or in a callee. The computation following the poll should run as a
// batch again. A failed thread start must preserve all of the results.
func TestParallelAfterPoll(t *testing.T) {
	requireWorkerTrace(t)
	for _, tc := range []struct{ name, prelude, body string }{
		{"loop", "", `left:=2; for left>0 {n=pass(n);left-=step}`},
		{"callee", `func wait(n,step int){for n>0{n-=step}}`, `wait(1,step);n=pass(n);wait(1,step);n=pass(n)`},
		{"imported", `import "example.org/check/delay"`, `delay.Wait(1,step);n=pass(n);delay.Wait(1,step);n=pass(n)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "delay/delay.go", `package delay
func Wait(n,step int){for n>0{n-=step}}`)
			write(t, dir, "main.go", "package main\n"+tc.prelude+`
const iterations=1<<20
func pass(n int)int{
 for i:=range iterations{n+=i}
 println("worker")
 return n
}
func run(out chan<- int,n,step int){
 `+tc.body+`
 out<-n
}
func main(){
 out:=make(chan int,4)
 for i:=range 4{go run(out,i,1)}
 total:=0
 for range 4{v:=<-out;total+=v}
 if total==4*iterations*(iterations-1)+6{println("pass")}
}`)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				checkLoopPoll(t, dir, true)
				app := filepath.Join(dir, "app")
				if got := traceWorkerBatch(t, app, "", 8); got != 6 {
					t.Fatalf("got %d helper jobs, want 6", got)
				}
				if got := traceWorkerBatch(t, app, "clone:error=EAGAIN", 8); got != 0 {
					t.Fatalf("got %d helper jobs with no available threads", got)
				}
			}
		})
	}
}

// The worker wakes main and yields. Main yields once in turn, letting
// the worker enqueue its next computation. Process shutdown must retire
// the incoming block without entering that computation.
func TestCancelPostPollCompute(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	write(t, dir, "main.go", parallelProgram+`
type block [2048]int
func pause(left,step int){for left>0{left-=step}}
func run(in <-chan *block, ready chan<- int,step int){
 p:=<-in
 ready<-p[0]
 left:=1
 for left>0 {
  n:=p[0]
  for i:=range iterations{n+=i}
  println("unexpected",n)
  left-=step
 }
}
func main(){
 in:=make(chan *block,1)
 ready:=make(chan int)
 p:=new(block)
 p[0]=3
 in<-p
 go run(in,ready,1)
 x:=<-ready
 pause(1,1)
 if x==3{println("pass")}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "A 1 B write -1 -B -A", 16384)
	}
}

// Observe the request itself. The timer and descriptor may finish
// before another worker is ready, so thread counts would be flaky.
func TestComputeAfterBlockingCall(t *testing.T) {
	for _, tc := range []struct{ name, pkg, call string }{
		{"timer", "time", "time.Sleep(1)"},
		{"file", "syscall", `b:=make([]byte,1);n,e:=syscall.Write(1,b[:0]);if n!=0||e!=nil{return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(`package main
import %q
func worker(out chan<- int){
 %s
 v:=0
 for i:=range 1<<20{v+=i}
 out<-v
}
func main(){
 out:=make(chan int)
 go worker(out)
 v:=<-out
 if v==(1<<20)*((1<<20)-1)/2{println("pass")}
}`, tc.pkg, tc.call))
			const marker = "own.state = ownershipComputing"
			overlay := runtimeSourceOverlay(t, "ownership_parallel_linux_amd64.go", [2]string{marker, `ownershipWrite("queued ");` + marker})
			if out, err := build(t, dir, "-ownership", overlay); err != nil {
				t.Fatalf("%v %s", err, out)
			}
			out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
			if err != nil || string(out) != "queued pass\n" {
				t.Fatalf("dispatch: %v %q", err, out)
			}
		})
	}
}
