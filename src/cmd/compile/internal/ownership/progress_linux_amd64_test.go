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
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func streamProgram(t *testing.T, name string) string {
	t.Helper()
	dir := setup(t)
	src, err := os.ReadFile(filepath.Join("testdata", name, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "main.go", string(src))
	return dir
}

// Exercise descriptor scheduling, loop-post ownership restoration and
// a worker draining pointer messages. A word can span any number of
// short reads, including a run longer than the channel's whole buffer.
func TestStreamWC(t *testing.T) {
	dir := streamProgram(t, "streamwc")
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, data := range [][]byte{
			nil, []byte(" \t\r\n\v\f"), []byte("one\x00two \xff\nthree"),
			bytes.Repeat([]byte{'x'}, 4096),
			append(bytes.Repeat([]byte{'x'}, 4095), ' ', 'y', '\n'),
			bytes.Repeat([]byte("alpha beta\t\ngamma"), 16385),
			bytes.Repeat([]byte{'x'}, (1<<18)+1),
		} {
			words := bytes.FieldsFunc(data, func(r rune) bool { return r == ' ' || r >= '\t' && r <= '\r' })
			want := fmt.Sprintf("%d %d %d\n", bytes.Count(data, []byte{'\n'}), len(words), len(data))
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = bytes.NewReader(data)
			if out, err := cmd.CombinedOutput(); err != nil || string(out) != want {
				t.Fatalf("%v %d bytes: got %q, %v, want %q", flags, len(data), out, err, want)
			}
		}
	}
}

const streamBlocks = 128

func TestStreamWCRelease(t *testing.T) {
	checkStreamRelease(t, "streamwc", fmt.Sprintf("0 1 %d\n", streamBlocks*4096))
}

func TestLogstatRelease(t *testing.T) {
	checkStreamRelease(t, "logstat", "0 0 1\n")
}

// A full block crosses the channel exactly once. The final empty
// block belongs to the reader. An input error cancels the waiting
// worker and leaves that same unsent block with the reader.
func checkStreamRelease(t *testing.T, name, want string) {
	t.Helper()
	dir := streamProgram(t, name)
	input := filepath.Join(dir, "input")
	if err := os.WriteFile(input, bytes.Repeat([]byte{'x'}, streamBlocks*4096), 0600); err != nil {
		t.Fatal(err)
	}
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, tc := range []struct {
			path, output string
			full         int
		}{
			{input, want, streamBlocks},
			{dir, name + ": read failed\n", 0},
		} {
			file, err := os.Open(tc.path)
			if err != nil {
				t.Fatal(err)
			}
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = file
			log, err := cmd.CombinedOutput()
			file.Close()
			if err != nil {
				t.Fatalf("%v: %s: %v", flags, tc.path, err)
			}
			full, empty := 0, 0
			stats, err := readLedger(bytes.NewReader(log), tc.output, func(g generation, value uint64) {
				if g.size != 4096+8 {
					return
				}
				switch value {
				case 0:
					empty++
				case 0x7878787878787878: // eight 'x' bytes
					full++
				default:
					t.Errorf("unexpected block contents %#x", value)
				}
			})
			if err != nil || full != tc.full || empty != 1 || stats.acquired != stats.released || stats.peakObjects > 8 {
				t.Fatalf("%v: %s: %d full, %d empty, %+v, %v", flags, tc.path, full, empty, stats, err)
			}
		}
	}
}

const fileHelpers = `package stream
import "syscall"
func Get(b []byte)(int,error){return read(b)}
func read(b []byte)(int,error){return syscall.Read(0,b)}
func Put(b []byte)(int,error){return syscall.Write(1,b)}
func Skip(b []byte)(int,error){if len(b)>1{return 0,nil};return syscall.Read(0,b)}
func Observe(b []byte)(int,error){println(cap(b));return syscall.Write(1,b)}
`

func TestScheduledLoopHelpers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "stream/file.go", fileHelpers)
	write(t, dir, "main.go", `package main
import("example.org/check/stream";"strconv")
func work(in <-chan int, done chan<- int){
	total:=0
	for n:=range in{total+=n}
	done<-total
}
func main(){
	in:=make(chan int)
	done:=make(chan int)
	go work(in,done)
	b:=make([]byte,8)
	for{
		n,err:=stream.Get(b)
		if err!=nil||n==0{break}
		in<-n
	}
	close(in)
	total:=<-done
	out:=make([]byte,0,8)
	out=strconv.AppendInt(out,int64(total),10)
	n,e:=stream.Put(out)
	if e!=nil||n!=len(out){println("failed")}
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		if flags != nil {
			checkLoopPoll(t, dir, false)
		}
		cmd := testenv.Command(t, filepath.Join(dir, "app"))
		cmd.Stdin = bytes.NewReader(bytes.Repeat([]byte("input"), 41))
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != "205" {
			t.Fatalf("%v: got %q, %v, want 205", flags, out, err)
		}
	}
}

// Do not execute intentional infinite loops. Verify the extra scheduling
// point in the linked program whenever a path can skip the file operation.
func TestScheduledLoopPaths(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"optional call", "for {if len(in)>0 {stream.Get(b)}}"},
		{"early continue", "for {if len(in)==0 {continue};stream.Get(b)}"},
		{"labeled continue", "L:for {for range 2 {if len(in)==0 {continue L}};stream.Get(b)}"},
		{"empty range", "for {for range len(in){stream.Get(b)}}"},
		{"switch miss", "for {switch len(in){case 1:stream.Get(b)}}"},
		{"before loop", "n,e:=stream.Get(b);for n>0&&e==nil{}"},
		{"early helper return", "for {stream.Skip(b)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "stream/file.go", fileHelpers)
			write(t, dir, "main.go", `package main
import("example.org/check/stream";"strconv")
func work(in <-chan int){for n:=range in{println(n)}}
func main(){
	in:=make(chan int)
	go work(in)
	b:=make([]byte,0,8)
	b=strconv.AppendInt(b,42,10)
	`+tc.body+`
}`)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				checkLoopPoll(t, dir, true)
			}
		})
	}
}

func TestScheduledLoopReject(t *testing.T) {
	dir := setup(t)
	write(t, dir, "stream/file.go", fileHelpers)
	write(t, dir, "main.go", `package main
import("example.org/check/stream";"strconv")
func work(in <-chan int){for n:=range in{println(n)}}
func main(){
	in:=make(chan int)
	go work(in)
	b:=make([]byte,0,8)
	b=strconv.AppendInt(b,42,10)
	stream.Observe(b)
}`)
	rejectProfilesWith(t, dir, "cannot observe a capacity")
}

func TestLoopPollTransitions(t *testing.T) {
	const park = "own.state = ownershipYielding\n\townershipPark(_Grunnable)"
	for _, tc := range []struct{ name, change string }{
		{"missing", "own.state = ownershipYielding"},
		{"duplicate", park + ";ownershipPark(_Grunnable)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func w(c chan int){c<-1;for{}}
func main(){c:=make(chan int);go w(c);println(<-c)}`)
			overlay := runtimeSourceOverlay(t, "ownership_parallel_linux_amd64.go", [2]string{park, tc.change})
			if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "incomplete loop suspension") {
				t.Fatalf("expected suspension rejection: %v %s", err, out)
			}
		})
	}
}

// Every worker has a live payload and a runnable continuation, including
// workers beyond the inline directory. No user defer runs on process exit.
func TestLoopPollCancellation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", "package main\n"+cellFactory+`
func late() {println("late")}
func work(ready chan<- int,i int) {
	p:=cell(i+1)
	defer late()
	ready<-1
	for {if *p==0{return}}
}
func main(){
	ready:=make(chan int,65)
	for i:=range 65 {go work(ready,i)}
	for range 65 {<-ready}
	println("ok")
}`)
	checkSuspendedOwners(t, dir, 8)
}

// Reslicing to the current length is in bounds but proves no progress.
// Every worker must yield with its original backing array still live.
// Force main and all the workers to share one processor.
func TestLoopPollReslice(t *testing.T) {
	t.Setenv("GOMAXPROCS", "1")
	dir := setup(t)
	write(t, dir, "main.go", `package main
func work(ready chan<- int,i int){
	s:=make([]int,8193)
	s[0]=i+1
	ready<-len(s)
	for len(s)!=0{s=s[:len(s)]}
	println("late")
}
func main(){
	ready:=make(chan int,65)
	for i:=range 65 {go work(ready,i)}
	for range 65 {<-ready}
	println("ok")
}`)
	checkSuspendedOwners(t, dir, 8193*8)
}

// The first poll sees both allocations. On the next trip p is empty,
// q owns the replacement, and main can cancel the queued continuation.
func TestLoopPollTransfer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", "package main\n"+cellFactory+`
func work(out chan<- int){
	p,q:=cell(1),cell(2)
	for {
		p=cell(3)
		q=p
		out<-*q
	}
}
func main(){out:=make(chan int);go work(out);if <-out==3{println("ok")}}`)
	checkReplacementLedger(t, dir, 8, []uint64{1, 2, 3}, 3)
}

func TestParallelLoopPoll(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	write(t, dir, "main.go", parallelProgram+`
func work(out chan int,n int){
	for i:=range iterations {n+=i}
	println("worker")
	for {select {case out<-n:return;default:}}
}
func main(){
	c:=make(chan int)
	for i:=range 4{go work(c,i)}
	total:=0
	for range 4 {n:=<-c;total+=n}
	if total==4*totalWork+6{println("pass")}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		checkLoopPoll(t, dir, true)
		if jobs := traceWorkerBatch(t, filepath.Join(dir, "app"), "", 4); jobs != 3 {
			t.Fatalf("got %d jobs on helper threads, want 3", jobs)
		}
	}
}

// The suspended call chain has three live owners. Main exits before
// the result of spin is available. All three frames release their
// owners in reverse order without committing results or running defers.
func TestPollHelperShutdown(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func cell(n int)*int{return new(n)}
func late(){println("unexpected defer")}
func spin()int{
	p:=cell(3)
	defer late()
	for *p==3{}
	return *p
}
func invoke()int{
	p:=cell(2)
	defer late()
	k:=spin()
	return *p+k
}
func wait(ready chan<- int){
	p:=cell(1)
	defer late()
	ready<-1
	v:=invoke()
	println(*p+v)
}
func main(){
	ready:=make(chan int,1)
	go wait(ready)
	<-ready
	println("ok")
}`)
	checkSuspendedFrames(t, dir, 3, func(id uint64) uint64 { return id })
}

func TestPollHelperLink(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func spin(){for{}}
func work(c chan int){c<-1;spin()}
func main(){c:=make(chan int);go work(c);<-c}`)
	const marker = "func ownershipReady(gp *g) {"
	overlay := runtimeSourceOverlay(t, "ownership_handoff_linux_amd64.go", [2]string{marker, marker + "\n ownershipYield()"})
	if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "runtime.ownershipReady cannot propagate cancellation from runtime.ownershipYield") {
		t.Fatalf("unexpected linker result: %v %s", err, out)
	}
}

// The worker and main each wait inside a helper for the other side.
// Even with one runnable thread, both must eventually return. The worker
// commits two scalar results to its caller before the send.
func TestPollHelperResume(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import "sync/atomic"

var ready, proceed atomic.Bool

func waitUntilReady() {
	for !ready.Load() {}
}

func awaitPermission() (int, int) {
	ready.Store(true)
	for !proceed.Load() {}
	return 19, 23
}

func run() int {
	x, y := awaitPermission()
	return x+y
}

func work(out chan<- int) { out <- run() }

func main() {
	out := make(chan int)
	go work(out)
	waitUntilReady()
	proceed.Store(true)
	if <-out == 42 {println("pass")}
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		if flags != nil {
			checkLoopPoll(t, dir, true)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		out, err := testenv.CommandContext(t, ctx, filepath.Join(dir, "app")).CombinedOutput()
		cancel()
		if err != nil || string(out) != "pass\n" {
			t.Fatalf("%v: %v %q", flags, err, out)
		}
	}
}

// Exercise the same exported signatures in a process without workers,
// a scheduled process, and a caller that imports only the forwarder.
// Both invocation sites of the private helper must use the same ABI.
func TestImportedSuspension(t *testing.T) {
	for _, tc := range []struct {
		name, leaf, want string
		poll             bool
	}{
		{"loop", `
func run(n,step int)(int,int){
	sum:=0
	for n>0{sum+=n;n-=step}
	return n,sum
}`, "20 12\n", true},
		{"timer", `
import "time"
func run(n,step int)(int,int){
	time.Sleep(time.Duration(n))
	return n,step
}`, "10 8\n", false},
		{"bounded", `
func run(n,step int)(int,int){
	sum:=0
	for range n{sum+=step}
	return n,sum
}`, "24 18\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", "package leaf\n"+tc.leaf+`
func Run(n,step int)(int,int){a,b:=run(n,step);return a,b}`)
			write(t, dir, "lib/lib.go", `package lib
import "example.org/check/leaf"
func Compute(n int)int{x,y:=leaf.Run(n,2);return x+y}`)
			const prefix = `package main
import "example.org/check/lib"
`
			const direct = `func main(){a:=lib.Compute(8);b:=lib.Compute(6);println(a,b)}`
			const scheduled = `func worker(c chan int){c<-lib.Compute(8)}
func main(){c:=make(chan int);go worker(c);b:=lib.Compute(6);a:=<-c;println(a,b)}`
			for _, body := range []string{direct, scheduled} {
				write(t, dir, "main.go", prefix+body)
				compareOutputs(t, dir, tc.want)
				checkLoopPoll(t, dir, body == scheduled && tc.poll)
				if out, err := build(t, dir, "-ownership", "-gcflags=all=-N -l"); err != nil {
					t.Fatalf("debug: %v %s", err, out)
				}
				checkLoopPoll(t, dir, body == scheduled && tc.poll)
				if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != tc.want {
					t.Fatalf("debug: %v %q", err, out)
				}
			}
		})
	}
}

// Cancellation crosses private and exported calls in two dependencies.
// No result store, user defer or ordinary continuation can run on shutdown.
func TestImportedSuspensionShutdown(t *testing.T) {
	for _, tc := range []struct{ name, imports, wait string }{
		{"loop", "", "for *p==3{}"},
		{"timer", `import "time"`, "time.Sleep(time.Hour)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", "package leaf\n"+tc.imports+`
//go:noinline
func Cell(n int)*int{return new(n)}
func Late(){println("unexpected defer")}
func spin()(int,int){
	p:=Cell(3)
	defer Late()
	`+tc.wait+`
	return *p,42
}
func Wait()(int,int){x,y:=spin();return x,y}`)
			write(t, dir, "lib/lib.go", `package lib
import "example.org/check/leaf"
func Invoke()int{
	p:=leaf.Cell(2)
	defer leaf.Late()
	x,y:=leaf.Wait()
	return *p+x+y
}`)
			write(t, dir, "main.go", `package main
import "example.org/check/lib"
//go:noinline
func cell(n int)*int{return new(n)}
func wait(ready chan<- int){
	p:=cell(1)
	ready<-1
	v:=lib.Invoke()
	println(*p+v)
}
func main(){ready:=make(chan int,1);go wait(ready);<-ready;println("ok")}`)
			checkSuspendedFrames(t, dir, 3, func(id uint64) uint64 { return id })
		})
	}
}

// The poll budget spans calls and belongs to a dispatch. The worker
// first runs exactly 129 polls, wakes main with a send and polls once
// more. The wake must interrupt its next allowance.
func TestPollBudget(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func advance(n, step int) {
	for n>0 {n-=step}
}
func work(c chan int) {
	advance(2,1)
	advance(3,1)
	advance(124,1)
	c<-1
	advance(1,1)
	c<-2
}
func main(){c:=make(chan int);go work(c);a:=<-c;b:=<-c;println(a,b)}`)
	const marker = "own.state = ownershipYielding"
	overlay := runtimeSourceOverlay(t, "ownership_parallel_linux_amd64.go", [2]string{marker, `ownershipWrite("y");` + marker})
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil || string(out) != "yyyy1 2\n" {
			t.Fatalf("%v: %v %q", flags, err, out)
		}
	}
}

func TestPollBudgetIsolation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func work(c chan int){c<-1;for{}}
func main(){c:=make(chan int);go work(c);<-c}`)
	const marker = "func ownershipReady(gp *g) {"
	overlay := runtimeSourceOverlay(t, "ownership_handoff_linux_amd64.go", [2]string{marker, marker + "\n ownershipPollBudget = 1"})
	if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "runtime.ownershipReady references private worker state runtime.ownershipPollBudget") {
		t.Fatalf("expected poll budget rejection: %v %s", err, out)
	}
}

func TestMandelbrot(t *testing.T) {
	dir := setup(t)
	for _, file := range []string{"go.mod", "main.go", "escape/escape.go"} {
		data, err := os.ReadFile(filepath.Join("testdata/mandelbrot", file))
		if err != nil {
			t.Fatal(err)
		}
		write(t, dir, file, string(data))
	}
	var want []byte
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		out, err := testenv.CommandContext(t, ctx, filepath.Join(dir, "app")).CombinedOutput()
		cancel()
		const header = "P5\n512 384\n255\n"
		if err != nil || !bytes.HasPrefix(out, []byte(header)) || len(out) != len(header)+512*384 {
			t.Fatalf("%v: %v, %d bytes, prefix %.40q", flags, err, len(out), out)
		}
		if flags == nil {
			want = out
			continue
		}
		checkLoopPoll(t, dir, false)
		if !bytes.Equal(out, want) {
			t.Fatalf("%v: pixel data differs from ordinary Go", flags)
		}
	}
}

func TestLogstat(t *testing.T) {
	dir := streamProgram(t, "logstat")
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, data := range []string{
			"", "\n\r\n\t\v \n", "ERROR\tbad\r\nWARN\nERR\n ERROR\xff\nWARN",
			"\u3000ERROR\u00a0record\nWARN\u0085a\n\xff message\n\x00\n",
			strings.Repeat(" ", 4095) + "\u3000WARN x\n" + strings.Repeat(" ", 65531) + "ERROR",
			strings.Repeat("WARN\tdata\nINFO\nERROR\n\n", 4097),
		} {
			var nerr, nwarn, other int
			for line := range strings.SplitSeq(data, "\n") {
				if fields := strings.Fields(line); len(fields) > 0 {
					switch fields[0] {
					case "ERROR":
						nerr++
					case "WARN":
						nwarn++
					default:
						other++
					}
				}
			}
			want := fmt.Sprintf("%d %d %d\n", nerr, nwarn, other)
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = strings.NewReader(data)
			if out, err := cmd.CombinedOutput(); err != nil || string(out) != want {
				t.Fatalf("%v %d bytes: got %q, %v, want %q", flags, len(data), out, err, want)
			}
		}
	}
}

// The read buffer can grow before the message is edited. Neither the
// comparison nor the final write can observe its spare capacity.
func TestEnvelope(t *testing.T) {
	dir := streamProgram(t, "envelope")
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, input := range [][]byte{
			nil, []byte("From x"), []byte("From \n"), []byte("From: test\nSubject: test\n"),
			[]byte("From sender\r\nSubject: hi\r\n\r\nFrom other\n"),
			append([]byte("From sender\n"), bytes.Repeat([]byte{0, '\n', 0xff}, 70001)...),
		} {
			want := input
			if after, ok := bytes.CutPrefix(input, []byte("From ")); ok {
				if _, rest, found := bytes.Cut(after, []byte{'\n'}); found {
					want = rest
				}
			}
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = bytes.NewReader(input)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil || !bytes.Equal(out, want) || stderr.Len() != 0 {
				t.Fatalf("%v input length %d: got %d bytes, want %d, %v %s", flags, len(input), len(out), len(want), err, stderr.Bytes())
			}
		}
	}
}

// A read method can return immediately on an empty buffer. Check both
// sides of the call, across export and before the worker loop backedge.
func TestScheduledBuffer(t *testing.T) {
	const read = `package stream
import "syscall"
type Input struct{fd int}
var Source = &Input{fd:0}
func(s *Input) Next(p []byte)(int,error){
`
	const done = `
return syscall.Read(s.fd,p)
}`
	const main = `package main
import "example.org/check/stream"
func drain()int{
`
	const loop = `
total:=0
for {
 n,err:=stream.Source.Next(b)
 if err!=nil || n==0 {return total}
 total+=n
}
}
func work(c chan int){c<-drain()}
func main(){c:=make(chan int);go work(c);println(<-c)}
`
	const guard = "if len(p)==0{return 0,nil}"
	const buf = "b:=make([]byte,8)"
	for _, tc := range []struct {
		name, guard, buf string
		valid            bool
	}{
		{"positive", guard, buf, true},
		{"commuted", "if 1>len(p){return 0,nil}", buf, true},
		{"nonzero", "if len(p)>0{return 0,nil}", buf, false},
		{"skip", "if len(p)==0||len(p)==8{return 0,nil}", buf, false},
		{"different bound", "if len(p)<2{return 0,nil}", buf, false},
		{"empty", guard, "b:=make([]byte,0,8)", false},
		{"shrink", guard, buf + ";b=b[:0]", false},
		{"reset input", "p=p[:0];" + guard, buf, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "stream/stream.go", read+tc.guard+done)
			write(t, dir, "main.go", main+tc.buf+loop)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				checkLoopPoll(t, dir, !tc.valid)
				if !tc.valid {
					continue
				}
				cmd := testenv.Command(t, filepath.Join(dir, "app"))
				cmd.Stdin = strings.NewReader("12345678901234567")
				if out, err := cmd.CombinedOutput(); err != nil || string(out) != "17\n" {
					t.Fatalf("got %q, %v", out, err)
				}
			}
		})
	}
}
