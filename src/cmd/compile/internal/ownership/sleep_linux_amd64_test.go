// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"context"
	"fmt"
	"internal/testenv"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Measure from the parent. The checked library does not need a wall
// clock to demonstrate that an absolute wait did not return early.
func TestSleepDuration(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"resolved timer", `func main(){f:=time.After; <-f(12*time.Millisecond);println("ok")}`},
		{"one shot", `
func main(){
 <-time.After(-1<<63)
 _= <-time.After(0)
 for range 3{<-time.After(4*time.Millisecond)}
 println("ok")
}`},
		{"worker deadline", `
func worker(c chan int){select{case <-time.After(12*time.Millisecond):c<-42;case <-c:}}
func main(){c:=make(chan int);go worker(c);if <-c==42{println("ok")}}`},
		{"nested deadline", `
func wait(d time.Duration){<-time.After(d)}
func worker(c chan int){wait(12*time.Millisecond);c<-42}
func main(){c:=make(chan int);go worker(c);if <-c==42{println("ok")}}`},
		{"direct", `
func delay(d time.Duration){time.Sleep(d)}
func main(){
	time.Sleep(-1<<63)
	time.Sleep(0)
	d:=12*time.Millisecond
	delay(d)
	if d.Nanoseconds()==12000000 && d.Milliseconds()==12 && d.Microseconds()==12000{println("ok")}
}`},
		{"nested helper", `
//go:noinline
func delay(d time.Duration){if d<=0{return};time.Sleep(d)}
func visit(n *int){delay(0);delay(12*time.Millisecond);*n+=2}
func wait(out chan int){n:=40;visit(&n);out<-n}
func main(){c:=make(chan int);go wait(c);delay(1);if <-c==42{println("ok")}}`},
		{"worker", `
func wait(out chan<- int){time.Sleep(12*time.Millisecond);out<-42}
func main(){out:=make(chan int);go wait(out);if <-out==42{println("ok")}}`},
		{"main", `
func ready(out chan<- int){out<-42}
func main(){out:=make(chan int);go ready(out);time.Sleep(12*time.Millisecond);if <-out==42{println("ok")}}`},
		{"both", `
func wait(in <-chan int,out chan<- int){x:= <-in;time.Sleep(6*time.Millisecond);out<-x}
func main(){
	in:=make(chan int);out:=make(chan int)
	go wait(in,out)
	time.Sleep(6*time.Millisecond)
	in<-42
	if <-out==42{println("ok")}
}`},
		{"repeated", `
func wait(out chan<- int){for i:=range 4{time.Sleep(3*time.Millisecond);out<-i}}
func main(){out:=make(chan int);go wait(out);for i:=range 4{if <-out!=i{return}};println("ok")}`},
		{"evaluate once", `
func duration(p *int)time.Duration{*p++;return 12*time.Millisecond}
func wait(out chan<- int){n:=0;time.Sleep(duration(&n));out<-n}
func main(){out:=make(chan int);go wait(out);if <-out==1{println("ok")}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"time\"\n"+tc.src)
			for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				start := time.Now()
				out, err := testenv.CommandContext(t, ctx, filepath.Join(dir, "app")).CombinedOutput()
				elapsed := time.Since(start)
				cancel()
				if err != nil || string(out) != "ok\n" || elapsed < 12*time.Millisecond {
					t.Fatalf("%v: elapsed %v, %v %q", flags, elapsed, err, out)
				}
			}
		})
	}
}

func TestSleepQueue(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
func wait(out chan<- int,i int){
	for range 3{time.Sleep(time.Duration(1+(127-i)%13)*time.Millisecond);out<-i}
}
func main(){
	out:=make(chan int,7)
	for i:=range 128{go wait(out,i)}
		sum:=0
		for range 3*128{sum+= <-out}
 if sum!=3*127*64{return}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

// Main can exit with dormant workers in multiple storage blocks.
// The timer queue holds no stack pointers. Every worker must resume
// only into cleanup, and shutdown cannot wait for a distant deadline.
func TestSleepCancellation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
//go:noinline
func cell(v int)*int{return new(v)}
func wait(ready chan<- int,i int){
	p:=cell(i+1)
	ready<-1
	time.Sleep(1<<63-1)
	println(*p)
}
func main(){
	ready:=make(chan int,65)
	for i:=range 65{go wait(ready,i)}
	for range 65{<-ready}
	println("ok")
}`)
	checkSuspendedOwners(t, dir, 8)
}

// Idle workers waiting on timers and runnable workers at loop polls
// must both release every owner exactly once during shutdown.
func checkSuspendedOwners(t *testing.T, dir string, size uint64) {
	t.Helper()
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		out, err := testenv.CommandContext(t, ctx, filepath.Join(dir, "app")).CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("%v: %v %q", flags, err, out)
		}
		var seen [65]bool
		stats, err := readLedger(bytes.NewReader(out), "ok\n", func(g generation, v uint64) {
			if g.size != size {
				return
			}
			if v == 0 || v > 65 || seen[v-1] {
				t.Fatalf("unexpected release %+v value %d", g, v)
			}
			seen[v-1] = true
		})
		if err != nil || stats.peakObjects < 65 {
			t.Fatalf("%v: %+v: %v", flags, stats, err)
		}
		for i, present := range seen {
			if !present {
				t.Errorf("payload %d was not released", i+1)
			}
		}
	}
}

func TestSleepReject(t *testing.T) {
	for _, tc := range []struct{ name, want, src string }{
		{"aliased channel", "ownership:", `func main(){c:=time.After(1);d:=c;<-d}`},
		{"used timestamp", "ownership:", `func main(){t:= <-time.After(1);println(t.Unix())}`},
		{"timestamp select", "ownership:", `func main(){select{case t:= <-time.After(1):println(t.Unix())}}`},
		{"winning send", "ownership:", `
func worker(c chan []byte){b:=make([]byte,32);select{case c<-b:println(b[0]);case <-time.After(time.Hour):println(len(b))}}
func main(){c:=make(chan []byte);go worker(c);b:= <-c;println(len(b))}`},
		{"joined send", "ownership:", `
func worker(c chan []byte){b:=make([]byte,32);select{case c<-b:case <-time.After(time.Hour):};println(len(b))}
func main(){c:=make(chan []byte);go worker(c);b:= <-c;println(len(b))}`},
		{"deadline in critical section", "ownership:", `
import "sync"
var mu sync.Mutex
func main(){mu.Lock();<-time.After(1);mu.Unlock()}`},
		{"owner result", "suspension requires a private helper with scalar or small pointer-free results", `
//go:noinline
func delay()*int{time.Sleep(time.Second);return new(1)}
func wait(out chan int){n:=delay();out<-*n}
func main(){c:=make(chan int);go wait(c);x:= <-c;println(x)}`},
		{"defer", "ownership:", `
func wait(out chan int){defer time.Sleep(time.Second);out<-1}
func main(){c:=make(chan int);go wait(c);x:= <-c;println(x)}`},
		{"lock", "ownership:", `
import "sync"
var mu sync.Mutex
func wait(out chan int){mu.Lock();time.Sleep(1);mu.Unlock();out<-1}
func main(){c:=make(chan int);go wait(c);x:= <-c;println(x)}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"time\"\n"+tc.src)
			rejectProfilesWith(t, dir, tc.want)
		})
	}
}

// Force EINTR on the first wait. The retry must use the same absolute
// monotonic deadline. Non-positive durations must not reach the kernel.
func TestSleepInterrupted(t *testing.T) {
	requireWorkerTrace(t)
	for _, tc := range []struct{ name, src string }{
		{"direct", `func main(){time.Sleep(0);time.Sleep(-1);time.Sleep(time.Millisecond);println("ok")}`},
		{"worker", `func wait(out chan int){time.Sleep(-1);time.Sleep(0);time.Sleep(time.Millisecond);out<-1}
func main(){c:=make(chan int);go wait(c);if <-c==1{println("ok")}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"time\"\n"+tc.src)
			if out, err := build(t, dir, "-ownership"); err != nil {
				t.Fatalf("%v %s", err, out)
			}
			trace := filepath.Join(dir, "events")
			app := filepath.Join(dir, "app")
			cmd := testenv.Command(t, "strace", "-qq", "-o", trace, "-e", "trace=clock_nanosleep", "-e", "inject=clock_nanosleep:error=EINTR:when=1", app)
			if out, err := cmd.CombinedOutput(); err != nil || string(out) != "ok\n" {
				t.Fatalf("%v %q", err, out)
			}
			b, err := os.ReadFile(trace)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(b)), "\n")
			if len(lines) != 2 || !strings.Contains(lines[0], "EINTR") || !strings.HasSuffix(lines[1], "= 0") {
				t.Fatalf("unexpected waits: %s", b)
			}
			a, _, _ := strings.Cut(lines[0], ")")
			z, _, _ := strings.Cut(lines[1], ")")
			if !strings.HasPrefix(a, "clock_nanosleep(CLOCK_MONOTONIC, TIMER_ABSTIME, {") || a != z {
				t.Fatalf("changed deadline: %s", b)
			}
		})
	}
}

func TestSleepTransitions(t *testing.T) {
	const park = "ownershipSetTimer(id, box)\n\t}\n\townershipPark(_Grunnable)"
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"missing park", park, "ownershipSetTimer(id,box)}", "incomplete timer suspension or wakeup"},
		{"extra park", park, park + ";ownershipPark(_Grunnable)", "incomplete timer suspension or wakeup"},
		{"missing wake", "ownershipReady(gp)", "_=gp", "incomplete timer suspension or wakeup"},
		{"missing pop", "\t\townershipPopTimer(box)", "", "missing timer operation runtime.ownershipPopTimer"},
		{"extra clock", "now := ownershipNow()\n\tfor q.root", "now:=ownershipNow();ownershipNow()\n for q.root", "unexpected timer operation runtime.ownershipNow"},
		{"missing wait", "ownershipWaitUntil(first.word)", "_=first.word", "unexpected timer operation runtime.ownershipNow"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "time"
func wait(out chan int){time.Sleep(time.Millisecond);out<-1}
func main(){c:=make(chan int);go wait(c);x:= <-c;println(x)}`)
			overlay := runtimeSourceOverlay(t, "ownership_timer_linux_amd64.go", [2]string{tc.old, tc.replacement})
			if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "ownership: "+tc.want) {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}

// Failure to read the monotonic clock or wait for a deadline cannot
// allow user code after Sleep to observe a successful early return.
func TestSleepFailure(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
func wait(c chan int){time.Sleep(time.Millisecond);c<-1}
func main(){c:=make(chan int);go wait(c);x:= <-c;println(x)}`)
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	for _, op := range []string{"clock_gettime", "clock_nanosleep"} {
		trace := filepath.Join(dir, op)
		cmd := testenv.Command(t, "strace", "-qq", "-o", trace, "-e", "trace="+op, "-e", "inject="+op+":error=EINVAL:when=1", filepath.Join(dir, "app"))
		out, err := cmd.CombinedOutput()
		if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 || len(out) != 0 {
			t.Fatalf("%s: %v %q", op, err, out)
		}
		b, err := os.ReadFile(trace)
		if err != nil || !bytes.Contains(b, []byte("EINVAL")) {
			t.Fatalf("%s: %v %s", op, err, b)
		}
	}
}

func TestSleepWorkloads(t *testing.T) {
	for _, file := range []string{"testdata/bench/deadlines/main.go", "testdata/bench/deadlinechoice/main.go", "testdata/compat/sleep.go"} {
		t.Run(filepath.Base(filepath.Dir(file)), func(t *testing.T) {
			src, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			dir := setup(t)
			write(t, dir, "main.go", string(src))
			checkProfiles(t, dir, "ok\n")
		})
	}
}

// Each of three frames holds one allocation when shutdown interrupts
// the innermost sleep. Neither normal continuations nor user defers may
// run after main exits. Every frame still owes one release.
func TestSleepHelperCancellation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
//go:noinline
func cell(n int)*int{return new(n)}
func report(){println("unexpected defer")}
func pause(){
	p:=cell(3)
	defer report()
	time.Sleep(1<<63-1)
	println(*p)
}
func invoke(f func()){f();println("unexpected callback return")}
func outer(){
	p:=cell(2)
	defer report()
	invoke(pause)
	println(*p)
}
func wait(ready chan<- int){
	p:=cell(1)
	defer report()
	ready<-1
	outer()
	println(*p)
}
func main(){
	ready:=make(chan int,1)
	go wait(ready)
	<-ready
	println("ok")
}`)
	checkSuspendedFrames(t, dir, 3, func(id uint64) uint64 { return id })
}

// Each recursive frame retains an allocation across the innermost
// suspension. The descending parameter is also the expected payload.
func TestSleepRecursiveCancellation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
//go:noinline
func cell(n int)*int{return new(n)}
func descend(n int){
	if n<=0{return}
	p:=cell(n)
	descend(n-1)
	if n==1{time.Sleep(1<<63-1)}
	println(*p)
}
func wait(ready chan<- int){ready<-1;descend(1024)}
func main(){
	ready:=make(chan int,1)
	go wait(ready)
	<-ready
	println("ok")
}`)
	checkSuspendedFrames(t, dir, 1024, func(id uint64) uint64 { return 1025 - id })
}

// Recovery resumes the caller, unlike scheduler shutdown. The
// recovered frame still owes a drop before the worker sends its result.
func TestSleepHelperRecovery(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
//go:noinline
func cell(n int)*int{return new(n)}
func pause() {
	p:=cell(42)
	defer func(){if recover()!=nil{println("ok")}}()
	time.Sleep(1)
	panic(*p)
}
func worker(c chan<-int){pause();c<-1}
func main(){c:=make(chan int);go worker(c);if <-c!=1{println("wrong")}}`)
	checkProfiles(t, dir, "ok\n")
	checkSuspendedFrames(t, dir, 1, func(uint64) uint64 { return 42 })
}

func checkSuspendedFrames(t *testing.T, dir string, count uint64, value func(uint64) uint64) {
	t.Helper()
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		out, err := testenv.CommandContext(t, ctx, filepath.Join(dir, "app")).CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("%v: %v %q", flags, err, out)
		}
		want := count
		stats, err := readLedger(bytes.NewReader(out), "ok\n", func(g generation, v uint64) {
			if g.size != 8 || g.id != want || v != value(want) {
				t.Errorf("expected owner %d, got %+v with value %d", want, g, v)
			}
			want--
		})
		if err != nil || want != 0 || stats.acquired != count || stats.peakObjects != count {
			t.Fatalf("missing suspended frame releases: %+v %v", stats, err)
		}
	}
}

func TestSleepHelperReject(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"defer", "", "defer pause()"},
		{"function value", "", "f:=pause;fp:=&f;(*fp)()"},
		{"deferred reference", "", "defer func(){pause()}()"},
		{"exported", "func Delay(){pause()}", "Delay()"},
		{"signed descent", "func f(n int)int{if n==0{pause();return 1};return f(n-1)}", "n:=f(-1);println(n)"},
		{"recursive base", "func f(n int)int{if n<=0{pause();return f(n-1)};return f(n-1)}", "n:=f(1);println(n)"},
		{"deferred value", "func f()int{pause();return 1}", "defer f()"},
		{"map tuple", "func f()(int,int){pause();return 1,2}", "m:=make(map[int]int);m[0],_=f()"},
		{"guarded", "func f()bool{pause();return true}", "if len(c)>0 && f(){println(1)}"},
		{"scalar alias", "func f(x,y *int)int{*x++;pause();return *y}", "x:=1;n:=f(&x,&x);println(n)"},
		{"escaping", "func f()int{pause();return 1};var fn=f", "fp:=&fn;n:=(*fp)();println(n)"},
		{"init", "func init(){pause()}", "pause()"},
		{"indirect", "func f(p func()){p()};func other(){}", "p:=pause;if len(c)>0{p=other};f(p)"},
		{"method", "type token int;func(n token) Delay(){pause()}", "token(1).Delay()"},
		{"mixed exit", "func another(){defer pause()}", "another()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "time"
func pause(){time.Sleep(1)}
`+tc.decl+`
func work(c chan int){`+tc.body+`;c<-42}
func main(){c:=make(chan int);go work(c);if <-c==42{println("ok")}}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestSleepHelperStaticCall(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
func pause(){time.Sleep(1)}
func f()int{pause();return 42}
var fn=f
func work(c chan int){n:=fn();c<-n}
func main(){c:=make(chan int);go work(c);println(<-c)}`)
	checkProfiles(t, dir, "42\n")
}

func TestSleepHelperReturn(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
func inc(p *int){*p++}
func wait(n *int,stop bool){
	defer inc(n)
	if stop{return}
	time.Sleep(1)
	*n+=10
}
func relay(n *int) {
	wait(n,true)
	wait(n,false)
}
func work(c chan<-int) {n:=9;relay(&n);c<-n}
func main(){
	c:=make(chan int)
	go work(c)
	n:=9
	relay(&n)
	v:= <-c
	if n+v==42{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestSleepHelperLink(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
func delay(){time.Sleep(1)}
func work(c chan int){delay();c<-1}
func main(){c:=make(chan int);go work(c);if <-c==1{println("ok")}}`)
	const marker = "func ownershipReady(gp *g) {"
	overlay := runtimeSourceOverlay(t, "ownership_handoff_linux_amd64.go", [2]string{marker, marker + "\n ownershipSleep(1,0)"})
	if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "runtime.ownershipReady cannot propagate cancellation from runtime.ownershipSleep") {
		t.Fatalf("unexpected linker result: %v %s", err, out)
	}
}

// The suspension happens in a helper before either send. Both buffers
// must still belong to the caller when scheduler shutdown unwinds it.
func TestSleepPacketFields(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", "package main\nimport \"time\"\n"+pairBuffers+`
func pause(){time.Sleep(1<<63-1)}
func produce(out chan<- []byte,ready chan<- int){
	p:=New()
	p.Key[0]=41
	p.Value[0]=42
	ready<-1
	pause()
	out<-p.Key
	out<-p.Value
}
func main(){
	out:=make(chan []byte)
	ready:=make(chan int,1)
	go produce(out,ready)
	if <-ready==1{println("ok")}
}`)
	checkSuspendedFrames(t, dir, 2, func(id uint64) uint64 { return 40 + id })
}

func TestSleepResults(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"indexed result", `func pause(){time.Sleep(1)}
func f()int{pause();return 1}`, "a:=[1]int{};a[0]=f();c<-a[0]+41"},
		{"indexed tuple", `func pause(){time.Sleep(1)}
func f()(int,int){pause();return 1,2}`, "var a [2]int;a[0],a[1]=f();c<-40*a[0]+a[1]"},
		{"indexed compound", `func f()int{time.Sleep(1);return 1}`, "a:=[1]int{41};a[0]+=f();c<-a[0]"},
		{"indexed parallel", `func f()int{time.Sleep(1);return 2}`, "var a [2]int;a[0],a[1]=40,f();c<-a[0]+a[1]"},
		{"send", `func f()int{time.Sleep(1);return 42}`, "c<-f()"},
		{"direct return", `func f(n int)int{time.Sleep(1);return n+1}
func g(n int)int{return f(n)}`, "n:=g(41);c<-n"},
		{"simultaneous", `func f(n int)(int,int){time.Sleep(1);return n+1,n-1}`, "x:=3;x,x=f(43);c<-x"},
		{"ignored", `func f(n int)(int,int){time.Sleep(1);return n+1,n-1}`, "_,y:=f(43);c<-y"},
		{"zero on recovery", `func f(n int)int{defer func(){recover()}();time.Sleep(1);if n<1{panic(1)};return n}`, "v:=f(0);c<-v+42"},
		{"signed zero", `func f(n int)int{if n==0{time.Sleep(1);return 42};return f(n-1)}`, "v:=f(12);c<-v"},
		{"recursive", `func f(n int)int{if n<=0{time.Sleep(1);return 42};return f(n-1)}`, "v:=f(1024);c<-v"},
		{"one", `func f(n int)int{time.Sleep(1);return n+1}`, "n:=f(41);c<-n"},
		{"borrow", `func f(n *int)int{time.Sleep(1);*n++;return *n}`, "x:=20;n:=f(&x);c<-n+x"},
		{"two", `func f(n int)(int,bool){time.Sleep(1);return n+1,true}`, "n,ok:=f(41);if ok{c<-n}"},
		{"forward", `func f(n int)(int,int){time.Sleep(1);return n+1,n-1}
func g(n int)(int,int){return f(n)}`, "x,y:=g(21);c<-x+y"},
		{"defer", `func add(n *int){*n++}
func f(n *int)int{defer add(n);time.Sleep(1);return *n+1}`, "x:=20;n:=f(&x);c<-n+x"},
		{"discard", `func f(n *int)int{time.Sleep(1);*n++;return 9}`, "x:=41;f(&x);c<-x"},
		{"loop", `func f(n int)int{time.Sleep(1);if n<42{return n+1};return n}`, "x:=0;for range 44{x=f(x)};c<-x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "time"
`+tc.decl+`
func work(c chan int){`+tc.body+`}
func main(){c:=make(chan int);go work(c);if <-c==42{println("ok")}}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

// Shutdown abandons the entire assignment, including a store that
// precedes the suspended call in the source. Inspect the destination
// at release to catch a write even if the worker never runs again.
func TestSleepIndexedShutdown(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"single", "a[0]=pause()"},
		{"compound", "a[0]*=pause()"},
		{"parallel", "a[0],a[0]=7,pause()"},
		{"tuple", "a[0],a[0]=pair()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "time"
//go:noinline
func cell()*[1]int{a:=new([1]int);a[0]=12;return a}
func pause()int{time.Sleep(1<<63-1);return 3}
func pair()(int,int){v:=pause();return v,7}
func work(c chan int){
 a:=cell()
 c<-1
 `+tc.body+`
 println(a[0])
}
func main(){c:=make(chan int,1);go work(c);<-c;println("ok")}`)
			checkSuspendedFrames(t, dir, 1, func(uint64) uint64 { return 12 })
		})
	}
}

func TestSleepResultShutdown(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
//go:noinline
func cell(n int)*int{return new(n)}
func report(){println("unexpected defer")}
func pause()(int,bool){
 p:=cell(3)
 defer report()
 time.Sleep(1<<63-1)
 return *p,true
}
func forward()int{
 p:=cell(2)
 defer report()
 v,ok:=pause()
 if ok{return v+*p}
 return 0
}
func work(c chan int){
 p:=cell(1)
 defer report()
 c<-1
 n:=forward()
 println(n,*p)
}
func main(){c:=make(chan int,1);go work(c);<-c;println("ok")}`)
	checkSuspendedFrames(t, dir, 3, func(id uint64) uint64 { return id })
}

// Use the host library as the oracle. In particular, converting the
// entire duration to float64 before division can lose low bits.
func TestDurationArithmetic(t *testing.T) {
	const min, max time.Duration = -1 << 63, 1<<63 - 1
	var src strings.Builder
	src.WriteString(`package main
import "time"
func check(d,m time.Duration, abs,trunc,round time.Duration, sec,min,hour float64)bool{
	return d.Abs()==abs && d.Truncate(m)==trunc && d.Round(m)==round &&
		d.Seconds()==sec && d.Minutes()==min && d.Hours()==hour
}
func main(){
`)
	for _, d := range []time.Duration{min, min + 1, -60000000001, -15, -5, -1, 0, 1, 5, 15, 3600000000001, max - 1, max} {
		for _, m := range []time.Duration{min, -1, 0, 1, 2, 10, time.Hour, max} {
			fmt.Fprintf(&src, "if !check(%d,%d,%d,%d,%d,%x,%x,%x){return}\n", d, m, d.Abs(), d.Truncate(m), d.Round(m), d.Seconds(), d.Minutes(), d.Hours())
		}
	}
	src.WriteString(`println("ok")
}`)
	dir := setup(t)
	write(t, dir, "main.go", src.String())
	checkProfiles(t, dir, "ok\n")
}

func TestSuspendingExpressionShutdown(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
//go:noinline
func cell(n int)*int{return new(n)}
func pause()(n int){
 p:=cell(3)
 n=19
 time.Sleep(1<<63-1)
 n+=*p
 return
}
func after()int{println("unexpected call");return 0}
func check()bool{
 p:=cell(2)
 return *p>0 && pause()+after()>*p
}
func work(c chan int){
 p:=cell(1)
 c<-1
 if *p==0 || check(){println("unexpected branch")}
 println(*p)
}
func main(){c:=make(chan int,1);go work(c);<-c;println("ok")}`)
	checkSuspendedFrames(t, dir, 3, func(id uint64) uint64 { return id })
}

func TestDeadlineSelect(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"single", `
func main(){
 select{case <-time.After(time.Hour):return;default:}
 select{case <-time.After(0):default:return}
 select{case <-time.After(1):println("ok")}
}`, "ok\n"},
		{"source order", `
func delay()time.Duration{println(1);return 0}
func value()int{println(2);return 2}
func worker(c chan *int, q,done chan int){select{case <-time.After(delay()):println(3);case q<-value():case c<-new(int):};done<-42}
func main(){
 c:=make(chan *int);q:=make(chan int)
 done:=make(chan int)
 go worker(c,q,done)
 x:= <-done
 println(x)
}`, "1\n2\n3\n42\n"},
		{"evaluated once", `
func delay(p *int)time.Duration{*p++;return time.Hour}
func worker(c chan int){c<-42}
func main(){
 c:=make(chan int);go worker(c)
 n:=0
 select{case <-time.After(delay(&n)):return;case x:= <-c:println(x,n);case <-time.After(delay(&n)):return}
}`, "42 2\n"},
		{"repeated", `
func worker(c chan int){for i:=range 1024{c<-i}}
func main(){
 c:=make(chan int);go worker(c)
 for i:=range 1024{
  select{case <-time.After(time.Hour):return;case x:= <-c:if x!=i{return}}
 }
 println("ok")
}`, "ok\n"},
		{"parallel expiry", `
func worker(c,out chan int,i int){
 select{case <-time.After(time.Hour):out<-0;case <-c:out<-0;case <-time.After(time.Duration(1+i%3)*time.Millisecond):out<-1}
}
func main(){
 c:=make(chan int);out:=make(chan int)
 for i:=range 129{go worker(c,out,i)}
 sum:=0
 for range 129{sum+= <-out}
 println(sum)
}`, "129\n"},
		{"withdraw", `
func worker(c,out chan int,i int){
 select{case <-time.After(time.Duration(60+i%7)*time.Second):out<-0;case v:= <-c:out<-v}
}
func main(){
 c:=make(chan int);out:=make(chan int,129)
 for i:=range 129{go worker(c,out,i)}
 for range 129{c<-1}
 sum:=0
 for range 129{sum+= <-out}
 println(sum)
}`, "129\n"},
		{"instant", `
func main(){
 var zero time.Time
 a:=time.Unix(42,-1)
 b:=time.Unix(-2,2000000001)
 println(zero.IsZero(),a.Unix(),a.Nanosecond(),b.Unix(),b.Nanosecond())
}`, "true 41 999999999 0 1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"time\"\n"+tc.src)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestDeadlineOwnership(t *testing.T) {
	for _, tc := range []struct{ name, run, wait string }{
		{"expired", `select{case c<-b:return;case <-time.After(time.Millisecond):ack<-len(b)}`, `if <-ack!=8193{return}`},
		{"sent", `select{case c<-b:case <-time.After(time.Hour):return}`, `b:= <-c;if len(b)!=8193{return}`},
		{"shutdown", `select{case c<-b:case <-time.After(time.Hour):println("expired")}`, ``},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "time"
func worker(c chan []byte,ack chan int) {
 b:=make([]byte,8193)
 ack<-0
 `+tc.run+`
}
func main(){
 c:=make(chan []byte);ack:=make(chan int)
 go worker(c,ack)
 <-ack
 `+tc.wait+`
 println("ok")
}`)
			checkProjection(t, dir, 8193, 1)
		})
	}
}

func TestDeadlineTransitions(t *testing.T) {
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"registration", "ownershipSetTimer(timer, own)", "_ = timer", "missing timer operation runtime.ownershipSetTimer"},
		{"withdrawal", "ownershipPopTimer(peer)", "", "unexpected timer operation runtime.ownershipClaimSelection"},
		{"claim", "ownershipClaimSelection(&match, channel, sending)", "", "missing timer operation runtime.ownershipClaimSelection"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "time"
func worker(c chan int){c<-42}
func main(){c:=make(chan int);go worker(c);select{case x:= <-c:println(x);case <-time.After(time.Hour):return}}`)
			overlay := runtimeSourceOverlay(t, "ownership_select_linux_amd64.go", [2]string{tc.old, tc.replacement})
			want := "ownership: " + tc.want
			if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, want) {
				t.Fatalf("want %q: %v %s", want, err, out)
			}
		})
	}
}

// Substitution is valid only for declarations controlled by the toolchain.
// A replacement body could have arbitrary observable effects.
func TestDeadlineDeclaration(t *testing.T) {
	const decl = "func After(d Duration) <-chan Time"
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
func main(){<-time.After(1)}`)
	overlay := packageSourceOverlay(t, "time", "ownership_linux_amd64.go",
		[2]string{"//go:noescape\n" + decl, decl + " { println(d); return nil }"})
	if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "invalid time.After declaration") {
		t.Fatalf("want timer declaration rejection: %v %s", err, out)
	}
}
