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
func Keep(p *Batch)*Batch{return p}
func note(p *Batch){if p[0]==0{println("deferred")}}
`

// A and B are the parent and worker stacks. Numbered mappings are payloads
// in allocation order. A minus denotes a release at the original address.
func TestPointerChannelHandoff(t *testing.T) {
	for _, tc := range []struct{ name, worker, main, events string }{
		{"unnamed allocation", `q:=<-c;if q[0]!=0{println("bad")}`, "c<-new(batch.Batch)", "A 1 B -1 -B write -A"},
		{"direct factory", `q:=<-c;if q[0]!=42{println("bad")}`, "c<-batch.New(42)", "A 1 B -1 -B write -A"},
		{"worker temporary", "c<-New(42)", `q:=<-c;if q[0]!=42{println("bad")}`, "A B 1 -B write -1 -A"},
		{"round trip", "q:=<-c;q[2047]=q[0]+1;c<-q", "p:=batch.New(40);c<-p;r:=<-c;if r[0]+r[2047]!=81{println(\"bad\")}", "A 1 B write -1 -B -A"},
		{"guarded receive", "p,ok:=<-c;if ok{_=p[0]}", "p:=batch.New(1);c<-p", "A 1 B -1 -B write -A"},
		{"imported returned owner", "q:=<-c;q[0]++;c<-q", "p:=batch.New(1);q:=batch.Keep(p);c<-q;r:=<-c;if r[0]!=2{println(\"bad\")}", "A 1 B write -1 -B -A"},
		{"promoted imported relay", "q:=<-c;q[0]++;c<-q", "p:=new(batch.Batch);p[0]=8;q:=batch.Keep(p);c<-q;r:=<-c;if r[0]!=9{println(\"bad\")}", "A 1 B write -1 -B -A"},
		{"promoted replacement", "q:=<-c;r:=new(Batch);r[0]=q[0]+1;b:=relay(r);c<-b", "a:=new(batch.Batch);a[0]=7;p:=a;c<-p;r:=<-c;if r[0]!=8{println(\"bad\")}", "A 1 B 2 write -2 -1 -B -A"},
		{"cancel promoted send", "q:=<-c;r:=new(Batch);r[0]=q[0]+1;c<-r", "p:=new(batch.Batch);c<-p", "A 1 B 2 write -2 -1 -B -A"},
		{"promoted across cancellation", "r:=new(Batch);r[0]=8;p:=<-c;q:=<-c;_=p[0]+q[0];c<-r", "p:=new(batch.Batch);c<-p", "A 1 B 2 write -1 -2 -B -A"},
		{"loop local new", "q:=<-c;if q[0]!=4{println(\"bad\")}", "for range 1{p:=new(batch.Batch);p[0]=4;c<-p}", "A 1 B -1 -B write -A"},
		{"untaken promoted send", "q:=<-c;_=q[0]", "p:=new(batch.Batch);if p[0]!=0{c<-p}", "A 1 write -1 -A"},
		{"queued then shared", "q:=<-c;q[0]++;c<-q", "d:=make(chan *batch.Batch,1);p:=batch.New(4);d<-p;q:=<-d;c<-q;r:=<-c;if r[0]!=5{println(\"bad\")}", "A 1 B write -1 -B -A"},
		{"worker queue cancelled", "q:=<-c;d:=make(chan *Batch,1);d<-q;x:=<-c;_=x[0]", "p:=batch.New(4);c<-p", "A 1 B write -1 -B -A"},
		{"replace received owner", "q:=<-c;q=New(q[0]+1);c<-q", "p:=batch.New(7);c<-p;r:=<-c;if r[0]!=8{println(\"bad\")}", "A 1 B 2 -1 write -2 -B -A"},
		{"cancel moved replacement", "q:=<-c;r:=New(q[0]+1);q=r;c<-q", "p:=batch.New(7);c<-p", "A 1 B 2 -1 write -2 -B -A"},
		{"cancel replaced owner", "q:=<-c;q=New(q[0]+1);c<-q", "p:=batch.New(7);c<-p", "A 1 B 2 -1 write -2 -B -A"},
		{"replace", "q:=<-c;r:=New(q[0]+1);c<-r", "p:=batch.New(7);c<-p;r:=<-c;if r[0]!=8{println(\"bad\")}", "A 1 B 2 write -2 -1 -B -A"},
		{"worker finishes", "q:=New(9);c<-q", "r:=<-c;if r[0]!=9{println(\"bad\")}", "A B 1 -B write -1 -A"},
		{"blocked receive", "q:=<-c;r:=<-c;_=q[0]+r[0]", "p:=batch.New(4);c<-p", "A 1 B write -1 -B -A"},
		{"matched receive", "q:=<-c;r:=<-c;_=q[0]+r[0]", "a:=batch.New(4);b:=batch.New(5);c<-a;c<-b", "A 1 2 B write -2 -1 -B -A"},
		{"matched receive with retained owner", "first:=<-c;keep:=New(11);r:=<-c;if first[0]+keep[0]+r[0]==20{println(\"late\")}", "a:=batch.New(4);b:=batch.New(5);c<-a;c<-b", "A 1 2 B 3 write -2 -3 -1 -B -A"},
		{"matched send with retained owner", "keep:=New(11);p:=New(4);c<-p;q:=New(5);c<-q;if keep[0]==11{println(\"late\")}", "a:=<-c;b:=<-c;if a[0]+b[0]!=9{println(\"bad\")}", "A B 1 2 3 write -3 -2 -1 -B -A"},
		{"captured matched receive", "q:=<-c;first:=func()int{return q[0]};if first()!=4{println(\"bad\")};r:=<-c;second:=func()int{return r[0]};if second()==5{println(\"late\")}", "a:=batch.New(4);b:=batch.New(5);c<-a;c<-b", "A 1 2 B write -2 -1 -B -A"},
		{"captured nested move", "q:=<-c;read:=func()int{return q[0]};if read()==4{r:=q;c<-r}", "p:=batch.New(4);get:=func()int{return p[0]};if get()!=4{println(\"bad\")};c<-p", "A 1 B write -1 -B -A"},
		{"blocked send", "p:=<-c;defer println(\"late\");c<-p", "p:=batch.New(5);c<-p", "A 1 B write -1 -B -A"},
		{"never started", "p:=New(9);c<-p", "p:=batch.New(4);_=p[0]", "A 1 -1 write -A"},
		{"pair delivery", "p:=New(4);q:=New(5);c<-p;c<-q", "p,q:=<-c,<-c;if p[0]!=4||q[0]!=5{println(\"bad\")}", "A B 1 2 write -2 -1 -B -A"},
		{"second blocked", "p,q:=<-c,<-c;println(p[0],q[0])", "p:=batch.New(1);c<-p", "A 1 B write -1 -B -A"},
		{"second matched", "p,q:=<-c,<-c;println(p[0],q[0])", "p:=batch.New(1);q:=batch.New(2);c<-p;c<-q", "A 1 2 B write -2 -1 -B -A"},
		{"call then blocked", "q:=<-c;p,r:=New(7),<-c;println(p[0],q[0],r[0])", "p:=batch.New(1);c<-p", "A 1 B 2 write -2 -1 -B -A"},
		{"call then matched", "q:=<-c;p,r:=New(7),<-c;println(p[0],q[0],r[0])", "p:=batch.New(1);q:=batch.New(2);c<-p;c<-q", "A 1 2 B 3 write -2 -3 -1 -B -A"},
		{"blocked before call", "q:=<-c;p,r:=<-c,New(7);println(p[0],q[0],r[0])", "p:=batch.New(1);c<-p", "A 1 B write -1 -B -A"},
		{"matched before call", "q:=<-c;p,r:=<-c,New(7);println(p[0],q[0],r[0])", "p:=batch.New(1);q:=batch.New(2);c<-p;c<-q", "A 1 2 B write -2 -1 -B -A"},
		{"pair overwrite blocked", "p,q:=New(3),New(4);p,q=<-c,<-c;println(p[0],q[0])", "p:=batch.New(1);c<-p", "A 1 B 2 3 write -1 -3 -2 -B -A"},
		{"pair overwrite matched", "p,q:=New(3),New(4);p,q=<-c,<-c;println(p[0],q[0])", "p:=batch.New(1);q:=batch.New(2);c<-p;c<-q", "A 1 2 B 3 4 write -2 -1 -4 -3 -B -A"},
		{"two deliveries", "p:=New(4);q:=New(5);c<-p;c<-q", "p:=<-c;q:=<-c;if p[0]+q[0]!=9{println(\"bad\")}", "A B 1 2 write -2 -1 -B -A"},
		{"branch send", "p:=<-c;_=p[0]", "for i:=range 2 {p:=batch.New(i);if i==1 {c<-p}}", "A 1 -1 2 B -2 -B write -A"},
		{"opposite defer arm", "q:=<-c;if q[0]==0 {defer note(q)} else {c<-q}", "p:=batch.New(1);c<-p;r:=<-c;if r[0]!=1 {println(\"bad\")}", "A 1 B write -1 -B -A"},
		{"move through relay", "p:=<-c;q:=relay(p);c<-q", "p:=batch.New(1);c<-p;r:=<-c;if r[0]!=1 {println(\"bad\")}", "A 1 B write -1 -B -A"},
		{"reuse receive slot", "for range 2 {p:=<-c;_=p[0]}", "p:=batch.New(1);c<-p", "A 1 B -1 write -B -A"},
		{"moved before join", "p:=New(0);if p[0]==0 {c<-p};r:=<-c;_=r[0]", "b:=<-c;_=b[0]", "A B 1 write -1 -B -A"},
		{"retained before join", "p:=New(9);q:=<-c;if q[0]==0 {c<-p};r:=<-c;_=q[0]+r[0]", "a:=batch.New(1);c<-a", "A 1 B 2 write -1 -2 -B -A"},
		{"nested move cancelled", "q:=<-c;if q[0]==1 {r:=q;c<-r}", "a:=batch.New(1);c<-a", "A 1 B write -1 -B -A"},
		{"worker closure before cancelled send", "q:=<-c;func(){q[0]++}();c<-q", "p:=batch.New(1);c<-p", "A 1 B write -1 -B -A"},
		{"finished closure borrow", "q:=<-c;c<-q", "p:=batch.New(1);func(){p[0]++}();c<-p;r:=<-c;if r[0]!=2 {println(\"bad\")}", "A 1 B write -1 -B -A"},
		{"finished range borrow", "q:=<-c;c<-q", "p:=batch.New(1);for range p[:1] {p[0]++};c<-p;r:=<-c;if r[0]!=2 {println(\"bad\")}", "A 1 B write -1 -B -A"},
		{"overwrite", "p:=New(1);p=<-c;_=p[0]", "p:=batch.New(1);c<-p", "A 1 B 2 -2 -1 -B write -A"},
		{"return to sender", "q:=<-c;q[0]++;c<-q", "p:=batch.New(8);c<-p;p=<-c;if p[0]!=9{println(\"bad\")}", "A 1 B write -1 -B -A"},
		{"overwrite held by defer", "p:=New(1);defer note(p);p=<-c;_=p[0]", "p:=batch.New(1);c<-p", "A 1 B 2 -2 -1 -B write -A"},
		{"unchanged defer argument", `p:=New(1);defer note(p);p=<-c;if p[0]!=0{println("bad")}`, "p:=batch.New(0);c<-p", "A 1 B 2 -2 -1 -B write -A"},
		{"delayed replacement blocked", `q:=<-c;p:=New(1);defer note(p);p=<-c;println(p[0],q[0])`, "p:=batch.New(1);c<-p", "A 1 B 2 write -2 -1 -B -A"},
		{"delayed replacement matched", `q:=<-c;p:=New(1);defer note(p);p=<-c;println(p[0],q[0])`, "p:=batch.New(1);q:=batch.New(0);c<-p;c<-q", "A 1 2 B 3 write -2 -3 -1 -B -A"},
		{"overwrite while blocked", "q:=<-c;p:=New(2);p=<-c;println(\"late\");_=p[0]+q[0]", "p:=batch.New(1);c<-p", "A 1 B 2 write -2 -1 -B -A"},
		{"overwrite after matching", "q:=<-c;p:=New(3);p=<-c;println(\"late\");_=p[0]+q[0]", "p:=batch.New(1);q:=batch.New(2);c<-p;c<-q", "A 1 2 B 3 write -2 -3 -1 -B -A"},
		{"refill cycle", "for range 64{q:=<-c;q[0]++;c<-q}", `p:=batch.New(1);for range 64{c<-p;p=<-c};if p[0]!=65{println("bad")}`, "A 1 B write -1 -B -A"},
		{"refill select", "for range 16{q:=<-c;q[0]++;c<-q}", `p:=batch.New(0);for range 16{select{case c<-p:case c<-p:};p=<-c};if p[0]!=16{println("bad")}`, "A 1 B write -1 -B -A"},
		{"refill cancelled", `q:=<-c;p:=New(0);for i:=range 2{if i==1{c<-p};p=<-c;println("late")};_=q[0]`, "p:=batch.New(1);c<-p", "A 1 B 2 write -2 -1 -B -A"},
		{"refill matched", `q:=<-c;p:=New(0);for i:=range 2{if i==1{c<-p};p=<-c;println("late")};_=q[0]`, "p:=batch.New(1);q:=batch.New(2);c<-p;c<-q", "A 1 2 B 3 write -2 -3 -1 -B -A"},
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
				t.Run(strings.Join(flags, " "), func(t *testing.T) { checkOwnershipMappingTrace(t, app, tc.events) })
			}
		})
	}
}

func checkOwnershipMappingTrace(t *testing.T, app, want string, payloadSizes ...int) {
	t.Helper()
	output := strings.Repeat("pass\n", strings.Count(want, "write"))
	if got := ownershipMappingTrace(t, app, output, payloadSizes...); got != want {
		t.Fatalf("mapping events %q, want %q", got, want)
	}
}

func ownershipMappingTrace(t *testing.T, app, output string, payloadSizes ...int) string {
	t.Helper()
	testenv.MustHaveExecPath(t, "strace")
	trace := filepath.Join(t.TempDir(), "trace")
	if out, err := testenv.Command(t, "strace", "-qq", "-o", trace, "true").CombinedOutput(); err != nil {
		t.Skipf("ptrace unavailable: %v %s", err, out)
	}
	out, err := testenv.Command(t, "strace", "-qq", "-e", "trace=mmap,mremap,munmap,write", "-o", trace, app).CombinedOutput()
	if err != nil || string(out) != output {
		t.Fatalf("trace: %v %q", err, out)
	}
	return strings.Join(workerMappingEvents(t, trace, payloadSizes...), " ")
}

func TestPointerChannelRejections(t *testing.T) {
	for _, tc := range []struct{ name, worker, main, want string }{
		{"direct local", "q:=<-c;_=q[0]", "var x batch.Batch;c<-&x", "pointer send requires a named heap owner"},
		{"new on private channel", "q:=<-c;_=q[0]", "d:=make(chan *batch.Batch,1);p:=new(batch.Batch);d<-p;c<-p", "cannot move a borrow or a moved owner"},
		{"refill continue", "q:=<-c;_=q[0]", "p:=new(batch.Batch);for i:=range 2{c<-p;if i==0{continue};p=<-c}", "cannot move an enclosing owner across a loop backedge"},
		{"refill break", "q:=<-c;_=q[0]", "p:=new(batch.Batch);for i:=range 2{c<-p;if i==0{break};p=<-c};_=p[0]", "expected a live owner or borrowed parameter"},
		{"refill range", "q:=<-c;_=q[0]", "p:=new(batch.Batch);for range p[:1]{c<-p;p=<-c}", "cannot move an enclosing owner across a loop backedge"},
		{"refill stale", "q:=<-c;_=q[0]", "p:=new(batch.Batch);for range 2{c<-p;_=p[0];p=<-c}", "expected a live owner or borrowed parameter"},
		{"new enclosing loop", "q:=<-c;_=q[0]", "p:=new(batch.Batch);for range 2{c<-p}", "cannot move an enclosing owner across a loop backedge"},
		{"new conditional use", "q:=<-c;_=q[0]", "p:=new(batch.Batch);if p[0]==0{c<-p};_=p[0]", "expected a live owner or borrowed parameter"},
		{"new retained view", "q:=<-c;_=q[0]", "p:=new(batch.Batch);s:=p[:];c<-p;_=s[0]", "local slice requires a fresh constant-size make or nil declaration"},
		{"new moved twice", "q:=<-c;_=q[0]", "p:=new(batch.Batch);c<-p;c<-p", "cannot move a borrow or a moved owner"},
		{"new retained by defer", "q:=<-c;_=q[0]", "p:=new(batch.Batch);defer note(p);c<-p", "cannot move an owner borrowed by defer"},
		{"deferred read before send", "q:=<-c;_=q[0]", "p:=new(batch.Batch);defer func(){_=p[0]}();c<-p", "cannot move an owner borrowed by defer"},
		{"unsupported deferred writer before move", "q:=<-c;_=q[0]", "p:=new(batch.Batch);defer func(){p[0]=1}();q:=p;c<-q", "defer requires a named function"},
		{"new with initializer", "q:=<-c;_=q[0]", "var v batch.Batch;p:=new(v);c<-p", "pointer binding requires a fresh owner"},
		{"unbound relay", "q:=<-c;_=q[0]", "p:=batch.New(1);c<-batch.Keep(p)", "pointer send requires a named heap owner"},
		{"nil", "q:=<-c;_=q[0]", "c<-nil", "pointer send requires a named heap owner"},
		{"read after send", "q:=<-c;_=q[0]", "p:=batch.New(1);c<-p;_=p[0]", "expected a live owner"},
		{"double send", "q:=<-c;_=q[0]", "p:=batch.New(1);c<-p;c<-p", "cannot move a borrow or a moved owner"},
		{"resend after branch", "q:=<-c;_=q[0]", "p:=batch.New(1);if p[0]==1 {c<-p};c<-p", "cannot move a borrow or a moved owner"},
		{"receive operand", "_=(<-c)[0]", "p:=batch.New(1);c<-p", "expected a borrow of live storage"},
		{"conditional send", "q:=<-c;_=q[0]", "p:=batch.New(1);if p[0]==1 {c<-p};_=p[0]", "expected a live owner"},
		{"retained slice", "q:=<-c;_=q[0]", "p:=batch.New(1);s:=p[:1];c<-p;s[0]=2", "local slice requires a fresh constant-size make or nil declaration"},
		{"local pointer queue", "q:=<-c;_=q[0]", "p:=batch.New(1);q:=make(chan *batch.Batch,1);q<-p;r:=<-q;c<-r;_=r[0]", "expected a live owner"},
		{"defer before join", "q:=<-c;_=q[0]", "p:=batch.New(1);if p[0]==0 {defer note(p)};c<-p", "cannot move an owner borrowed by defer"},
		{"closure after join", "q:=<-c;_=q[0]", "p:=batch.New(1);if p[0]==1 {c<-p};func(){p[0]++}()", "expected a live owner"},
		{"deferred borrow", "q:=<-c;_=q[0]", "p:=batch.New(1);defer note(p);c<-p", "cannot move an owner borrowed by defer"},
		{"loop backedge", "q:=<-c;_=q[0]", "p:=batch.New(1);for range 2 {c<-p}", "cannot move an enclosing owner across a loop backedge"},
		{"range borrow still live", "q:=<-c;_=q[0]", "p:=batch.New(1);for range p[:1] {c<-p}", "cannot move an enclosing owner across a loop backedge"},
		{"loop post", "q:=<-c;_=q[0]", "p:=batch.New(1);for i:=0;i<2;c<-p {i++}", "pointer send requires a named heap owner"},
		{"discard stale", "<-c", "p:=batch.New(1);c<-p;_=p[0]", "expected a live owner"},
		{"blank resend", "_=<-c", "p:=batch.New(1);c<-p;c<-p", "cannot move a borrow or a moved owner"},
		{"overwrite then send retained", "p:=New(1);defer note(p);c<-p;p=<-c;_=p[0]", "p:=batch.New(1);c<-p", "cannot move an owner borrowed by defer"},
		{"overwrite held by range", "p:=New(1);for range p[:1]{p=<-c;_=p[0]}", "p:=batch.New(1);c<-p", "cannot replace an owner borrowed by range"},
		{"unchecked comma ok", "p,ok:=<-c;_=ok;_=p[0]", "p:=batch.New(1);c<-p", "test the receive status before using either binding"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "batch/batch.go", batchFactory+"func Worker(c chan *Batch){"+tc.worker+"}")
			write(t, dir, "main.go", "package main\nimport \"example.org/check/batch\"\nfunc note(p *batch.Batch){_=p[0]}\nfunc main(){c:=make(chan *batch.Batch);go batch.Worker(c);"+tc.main+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v\n%s", err, out)
			}
			out, err := build(t, dir, "-ownership")
			if err == nil || !strings.Contains(out, ": ownership: "+tc.want) {
				t.Fatalf("expected %q: %v\n%s", tc.want, err, out)
			}
		})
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

// Each call through acquire returns a distinct heap owner. Main holds the
// reply at its marker while the suspended worker still owns the request.
func TestNestedGenericHandoff(t *testing.T) {
	dir := setup(t)
	write(t, dir, "cell/cell.go", `package cell
func fresh[T ~int](v T) *T { p:=new(T); *p=v; return p }
func Acquire[T ~int](v T) *T { return fresh(v) }
`)
	write(t, dir, "main.go", `package main
import "example.org/check/cell"
func worker(c chan *int) {
	p:=<-c
	q:=cell.Acquire(*p+1)
	c<-q
	println("late")
}
func main() {
	c:=make(chan *int)
	go worker(c)
	p:=cell.Acquire(41)
	c<-p
	q:=<-c
	if *q==42 {println("pass")}
}
`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		checkWorkerPools(t, filepath.Join(dir, "app"), 2, 0)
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

// An inlineable factory gives both Gs real heap ownership. The only output
// is main's deferred borrow, before either caller-owned drop.
func TestPointerChannelMainDefer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "batch/batch.go", strings.Replace(batchFactory, "//go:noinline\n", "", 1)+
		"func Worker(c chan<- *Batch){p:=New(2);c<-p}")
	write(t, dir, "main.go", `package main
import "example.org/check/batch"
func report(p *batch.Batch){if p[0]==1{println("pass")}}
func main(){p:=batch.New(1);defer report(p);c:=make(chan *batch.Batch);go batch.Worker(c);q:=<-c;if q[0]!=2{println("bad")}}
`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		app := filepath.Join(dir, "app")
		if out, err := testenv.Command(t, app).CombinedOutput(); err != nil || string(out) != "pass\n" {
			t.Fatalf("run %v: %v %q", flags, err, out)
		}
		t.Run(strings.Join(flags, " "), func(t *testing.T) { checkOwnershipMappingTrace(t, app, "A 1 B 2 -B write -2 -1 -A") })
	}
}

// Only the inner p crosses the channel. Both names have the same type, but
// the outer allocation remains in main's frame and occupies no pool slot.
func TestPointerChannelPromotedShadow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Page [512]int
func worker(c chan *Page){p:=<-c;c<-p}
func main(){
	p:=new(Page);p[0]=5
	c:=make(chan *Page);go worker(c)
	{p:=new(Page);p[0]=7;c<-p}
	q:=<-c
	if q[0]+p[0]==12{println("pass")}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		checkWorkerPools(t, filepath.Join(dir, "app"), 0, 1)
	}
}

// The projection dies before the containing allocation crosses the channel.
// Keep the same allocation through a worker loan, with and without a reply.
func TestProjectedHandoff(t *testing.T) {
	dir := setup(t)
	const leaf = `package batch
type Pair struct {X,Y int}
type Page struct {First int; Data [1023]Pair; Last int}
func New()*Page{return new(Page)}
func (p *Page) Next(){p.First++;p.Last++}
func Worker(c chan *Page){
	p:=<-c
	v:=&p.Data[1022].Y
	p.Next()
	*v+=2
	c<-p
}
`
	const main = `package main
import "example.org/check/batch"
func main(){
	c:=make(chan *batch.Page)
	go batch.Worker(c)
	p:=batch.New()
	v:=&p.Data[1022].Y
	p.Next()
	*v=40
	c<-p
`
	write(t, dir, "batch/batch.go", leaf)
	for _, reply := range []string{"", "q:=<-c;if q.First!=2||q.Last!=2||q.Data[1022].Y!=42{return}"} {
		write(t, dir, "main.go", main+reply+"\nprintln(\"pass\")}")
		for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
			if out, err := build(t, dir, flags...); err != nil {
				t.Fatalf("%v: %v %s", flags, err, out)
			}
			checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "A 1 B write -1 -B -A", 16384)
		}
	}
	// Moving an allocation before the last use of an interior pointer
	// invalidates that pointer on every path that crosses the send.
	write(t, dir, "main.go", main+"*v=0}")
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
		t.Fatalf("loan after send: %v %s", err, out)
	}
}
