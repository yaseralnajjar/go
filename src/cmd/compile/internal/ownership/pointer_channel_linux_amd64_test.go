// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const batchFactory = `package batch
type Batch [2048]int
//go:noinline
func New(v int)*Batch{p:=new(Batch);p[0]=v;return p}
func relay(p *Batch)*Batch{return p}
func note(p *Batch){if p[0]==0{println("deferred")}}
`

// A and B are the parent and worker stacks. Numbered mappings are payloads
// in allocation order. A minus denotes a release at the original address.
func TestPointerChannelHandoff(t *testing.T) {
	for _, tc := range []struct{ name, worker, main, events string }{
		{"round trip", "q:=<-c;q[2047]=q[0]+1;c<-q", "p:=batch.New(40);c<-p;r:=<-c;if r[0]+r[2047]!=81{println(\"bad\")}", "A 1 B write -1 -B -A"},
		{"replace", "q:=<-c;r:=New(q[0]+1);c<-r", "p:=batch.New(7);c<-p;r:=<-c;if r[0]!=8{println(\"bad\")}", "A 1 B 2 write -2 -1 -B -A"},
		{"worker finishes", "q:=New(9);c<-q", "r:=<-c;if r[0]!=9{println(\"bad\")}", "A B 1 -B write -1 -A"},
		{"blocked receive", "q:=<-c;r:=<-c;_=q[0]+r[0]", "p:=batch.New(4);c<-p", "A 1 B write -1 -B -A"},
		{"matched receive", "q:=<-c;r:=<-c;_=q[0]+r[0]", "a:=batch.New(4);b:=batch.New(5);c<-a;c<-b", "A 1 2 B write -2 -1 -B -A"},
		{"blocked send", "p:=<-c;defer println(\"late\");c<-p", "p:=batch.New(5);c<-p", "A 1 B write -1 -B -A"},
		{"never started", "p:=New(9);c<-p", "p:=batch.New(4);_=p[0]", "A 1 write -1 -A"},
		{"two deliveries", "p:=New(4);q:=New(5);c<-p;c<-q", "p:=<-c;q:=<-c;if p[0]+q[0]!=9{println(\"bad\")}", "A B 1 2 write -2 -1 -B -A"},
		{"branch send", "p:=<-c;_=p[0]", "for i:=range 2 {p:=batch.New(i);if i==1 {c<-p}}", "A 1 -1 2 B -2 -B write -A"},
		{"opposite defer arm", "q:=<-c;if q[0]==0 {defer note(q)} else {c<-q}", "p:=batch.New(1);c<-p;r:=<-c;if r[0]!=1 {println(\"bad\")}", "A 1 B write -1 -B -A"},
		{"move through relay", "p:=<-c;q:=relay(p);c<-q", "p:=batch.New(1);c<-p;r:=<-c;if r[0]!=1 {println(\"bad\")}", "A 1 B write -1 -B -A"},
		{"finished closure borrow", "q:=<-c;c<-q", "p:=batch.New(1);func(){p[0]++}();c<-p;r:=<-c;if r[0]!=2 {println(\"bad\")}", "A 1 B write -1 -B -A"},
		{"finished range borrow", "q:=<-c;c<-q", "p:=batch.New(1);for range p[:1] {p[0]++};c<-p;r:=<-c;if r[0]!=2 {println(\"bad\")}", "A 1 B write -1 -B -A"},
		{"loop local", "for range 4 {p:=<-c;p[0]++;c<-p}", "p:=batch.New(8);c<-p;for range 3 {q:=<-c;c<-q};r:=<-c;if r[0]!=12{println(\"bad\")}", "A 1 B write -1 -B -A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "batch/batch.go", batchFactory+"func Worker(c chan *Batch){"+tc.worker+"}")
			write(t, dir, "main.go", "package main\nimport \"example.org/check/batch\"\nfunc main(){c:=make(chan *batch.Batch);go batch.Worker(c);"+tc.main+";println(\"pass\")}")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=example.org/check/batch=-N -l"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v\n%s", flags, err, out)
				}
				app := filepath.Join(dir, "app")
				if tc.name == "round trip" {
					checkHandoffSymbols(t, app, "runtime.ownershipExchangePointerCore")
				}
				if out, err := testenv.Command(t, app).CombinedOutput(); err != nil || string(out) != "pass\n" {
					t.Fatalf("run %v: %v %q", flags, err, out)
				}
				t.Run("mappings", func(t *testing.T) { checkPointerChannelTrace(t, app, tc.events) })
			}
		})
	}
}

func checkPointerChannelTrace(t *testing.T, app, want string) {
	t.Helper()
	testenv.MustHaveExecPath(t, "strace")
	trace := filepath.Join(t.TempDir(), "trace")
	if out, err := testenv.Command(t, "strace", "-qq", "-o", trace, "true").CombinedOutput(); err != nil {
		t.Skipf("ptrace unavailable: %v %s", err, out)
	}
	out, err := testenv.Command(t, "strace", "-qq", "-e", "trace=mmap,munmap,write", "-o", trace, app).CombinedOutput()
	if err != nil || string(out) != "pass\n" {
		t.Fatalf("trace: %v %q", err, out)
	}
	if got := strings.Join(workerMappingEvents(t, trace), " "); got != want {
		t.Fatalf("mapping events %q, want %q", got, want)
	}
}

// At main's marker it holds the reply while the worker still owns the request.
// Inspect the real occupancy to distinguish a duplicated drop from a leak.
func TestPointerChannelPools(t *testing.T) {
	for _, tc := range []struct {
		name, typ, place string
		cells, pages     int
	}{
		{"cell", "int", "*p", 2, 0},
		{"page", "[512]int", "p[511]", 0, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			src := `package main
//go:noinline
func fresh(v int) *T { p:=new(T);TARGET=v;return p }
func worker(c chan *T){p:=<-c;q:=fresh(TARGET+1);c<-q}
func main(){c:=make(chan *T);go worker(c);a:=fresh(7);c<-a;p:=<-c;if TARGET==8 {println("pass")}}
`
			src = strings.ReplaceAll(src, "TARGET", tc.place)
			write(t, dir, "main.go", strings.NewReplacer("*T", "*"+tc.typ, "new(T)", "new("+tc.typ+")").Replace(src))
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v\n%s", flags, err, out)
				}
				checkWorkerPools(t, filepath.Join(dir, "app"), tc.cells, tc.pages)
			}
		})
	}
}

func TestPointerChannelDeadlock(t *testing.T) {
	const send = "p:=newCell();c<-p"
	const receive = "p:=<-c;_=*p"
	for _, tc := range []struct{ name, worker, main string }{
		{"send send", send, send},
		{"receive receive", receive, receive},
		{"send after worker returns", "", send},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc newCell()*int{return new(int)}\nfunc w(c chan *int){"+tc.worker+"}\nfunc main(){c:=make(chan *int);go w(c);"+tc.main+"}")
			if out, err := build(t, dir, "-ownership"); err != nil {
				t.Fatalf("build: %v\n%s", err, out)
			}
			out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
			if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != 2 || string(out) != "fatal error: all goroutines are asleep - deadlock!\n" {
				t.Fatalf("run: %v %q", err, out)
			}
		})
	}
}
