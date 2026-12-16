// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"context"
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
		{"direct", `
func delay(d time.Duration){time.Sleep(d)}
func main(){
	time.Sleep(-1<<63)
	time.Sleep(0)
	d:=12*time.Millisecond
	delay(d)
	if d.Nanoseconds()==12000000 && d.Milliseconds()==12 && d.Microseconds()==12000{println("ok")}
}`},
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
			if g.size != 8 {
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
		{"helper", "scheduled time.Sleep", `
//go:noinline
func delay(){time.Sleep(time.Second)}
func wait(out chan int){delay();out<-1}
func main(){c:=make(chan int);go wait(c);x:= <-c;println(x)}`},
		{"file", "cannot overlap blocking file operations", `
import "syscall"
func wait(out chan int){time.Sleep(time.Second);out<-1}
func main(){c:=make(chan int);go wait(c);p:=make([]byte,1);n,e:=syscall.Read(0,p);x:= <-c;println(n,e==nil,x)}`},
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
	const park = "ownershipSetTimer(id, box)\n\townershipPark(_Grunnable)"
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"missing park", park, "ownershipSetTimer(id,box)", "incomplete timer suspension or wakeup"},
		{"extra park", park, park + ";ownershipPark(_Grunnable)", "incomplete timer suspension or wakeup"},
		{"missing wake", "ownershipReady(gp)", "_=gp", "incomplete timer suspension or wakeup"},
		{"missing pop", "\t\townershipPopTimer()", "", "missing timer operation runtime.ownershipPopTimer"},
		{"extra clock", "now := ownershipNow()", "now:=ownershipNow();ownershipNow()", "unexpected timer operation runtime.ownershipNow"},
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
	for _, file := range []string{"testdata/bench/deadlines/main.go", "testdata/compat/sleep.go"} {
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
