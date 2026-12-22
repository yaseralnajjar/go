// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bufio"
	"bytes"
	"context"
	"internal/testenv"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Withhold input until a timer and an imported write have completed.
// There are more blocked readers than compute slots. Any reader,
// including main, can get the one byte. All others must observe EOF.
func TestWorkerFileProgress(t *testing.T) {
	dir := setup(t)
	write(t, dir, "relay/send.go", `package relay
import "syscall"
func Send(b []byte) int {
	n, err := syscall.Write(syscall.Stdout,b)
	if err != nil {return -1}
	return n
}`)
	write(t, dir, "main.go", `package main
import ("example.org/check/relay";"syscall";"time")
func read() int {
	p:=make([]byte,1)
	n,e:=syscall.Read(syscall.Stdin,p)
	if e!=nil{return -1}
	if n==1{return int(p[0])}
	return 0
}
func reader(c chan int) {c<-read()}
func marker(c chan int){
	time.Sleep(2*time.Millisecond)
	p:=make([]byte,1)
	p[0]=42
	c<-relay.Send(p)
	println("ready")
}
func main(){
	c:=make(chan int,13)
	for range 12{go reader(c)}
	go marker(c)
	total:=read()
	for range 13{n:=<-c;total+=n}
	println(total)
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for range 5 {
			out, tail := inputAfter(t, "ready\n", 65, filepath.Join(dir, "app"))
			if out != "*" || tail != "66\n" {
				t.Fatalf("%v: stdout %q stderr %q", flags, out, tail)
			}
		}
	}
}

// A read must not keep the process alive, and its caller cannot be
// resumed for cancellation while the kernel holds the buffer.
func TestWorkerFileExit(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("syscall";"time")
func worker(c chan int){
	p:=make([]byte,131072)
	n,e:=syscall.Read(syscall.Stdin,p)
	println("continued",n,e==nil)
	c<-n
}
func main(){
	c:=make(chan int)
	for range 9{go worker(c)}
	time.Sleep(5*time.Millisecond)
	println("exit")
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		cmd := testenv.CommandContext(t, ctx, filepath.Join(dir, "app"))
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := cmd.CombinedOutput()
		in.Close()
		if err != nil || string(out) != "exit\n" {
			t.Fatalf("%v: %v %q", flags, err, out)
		}
	}
}

// A lone worker can run a blocking syscall on the scheduler M.
// Keeping a timer pending instead requires a separate M, even when
// the queue is empty and each call happens to return immediately.
func TestWorkerFileReuse(t *testing.T) {
	requireWorkerTrace(t)
	const worker = `func work(c chan int){
	p:=make([]byte,131072)
	total:=0
	for range 32 {
		n,e:=syscall.Read(-1,p)
		if n!=-1||e!=syscall.EBADF{return}
		m,w:=syscall.Write(1,p[:0])
		if m!=0||w!=nil{return}
		total++
	}
	c<-total
}
`
	for _, tc := range []struct {
		name, imports, setup string
		starts               int
	}{
		{"alone", "", "", 0},
		{"timer", `import "time"
func timer(c chan int){time.Sleep(time.Hour);c<-0}
`, "go timer(c)", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"syscall\"\n"+tc.imports+worker+`
func main(){
	c:=make(chan int)
	`+tc.setup+`
	go work(c)
	n:=<-c
	println(n)
}`)
			if out, err := build(t, dir, "-ownership"); err != nil {
				t.Fatalf("%v %s", err, out)
			}
			app := filepath.Join(dir, "app")
			trace := filepath.Join(dir, "trace")
			ownershipMappingTrace(t, app, "32\n")
			for _, fail := range []bool{false, true} {
				args := []string{"-qq", "-o", trace, "-e", "trace=clone"}
				if fail {
					args = append(args, "-e", "inject=clone:error=EAGAIN:when=1+")
				}
				out, err := testenv.Command(t, "strace", append(args, app)...).CombinedOutput()
				log, readErr := os.ReadFile(trace)
				if readErr != nil || bytes.Count(log, []byte("clone(")) != tc.starts {
					t.Fatalf("want %d helper starts: %v %s", tc.starts, readErr, log)
				}
				if fail && tc.starts > 0 {
					exit, ok := err.(*exec.ExitError)
					if !ok || exit.ExitCode() != 2 || len(out) != 0 || !strings.Contains(string(log), "EAGAIN") {
						t.Fatalf("want failure before descriptor access: %v %q %s", err, out, log)
					}
				} else if err != nil || string(out) != "32\n" {
					t.Fatalf("worker: %v %q", err, out)
				}
			}
		})
	}
}

// Withhold input until the entire group has begun each round. A single
// spare cannot service the next burst without creating new threads.
func TestWorkerFileBursts(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func reader(start,ready,done chan int){
 p:=make([]byte,1)
 for range 6{
  <-start
  ready<-1
  n,e:=syscall.Read(syscall.Stdin,p)
  if e!=nil||n!=1{return}
  done<-int(p[0])
 }
}
func main(){
 start:=make(chan int)
 ready:=make(chan int,3)
 done:=make(chan int)
 for range 3{go reader(start,ready,done)}
 total:=0
 for range 6{
  for range 3{start<-1}
  for range 3{<-ready}
  println("ready")
  for range 3{n:=<-done;total+=n}
 }
 println(total)
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		trace := filepath.Join(dir, "trace")
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		cmd := testenv.CommandContext(t, ctx, "strace", "-qq", "-e", "trace=clone,mmap,munmap", "-o", trace, filepath.Join(dir, "app"))
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		log, err := cmd.StderrPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		stop := context.AfterFunc(ctx, func() { in.Close(); log.Close() })
		defer stop()
		r := bufio.NewReader(log)
		for i := range 6 {
			line, err := r.ReadString('\n')
			if err != nil || line != "ready\n" {
				t.Fatalf("round %d: %q, %v", i, line, err)
			}
			if _, err := io.WriteString(in, "123"); err != nil {
				t.Fatal(err)
			}
		}
		in.Close()
		tail, readErr := io.ReadAll(r)
		if err := cmd.Wait(); err != nil || readErr != nil || string(tail) != "900\n" {
			t.Fatalf("%v: %v, %v, %q", flags, err, readErr, tail)
		}
		data, err := os.ReadFile(trace)
		if err != nil {
			t.Fatal(err)
		}
		var mappings strings.Builder
		starts := 0
		for line := range strings.Lines(string(data)) {
			if strings.HasPrefix(line, "clone(") {
				starts++
			} else {
				mappings.WriteString(line)
			}
		}
		if starts != 3 {
			t.Fatalf("%v: started %d helpers for three concurrent readers", flags, starts)
		}
		parseWorkerMappings(t, mappings.String())
	}
}

// Conversion errors do not enter the kernel. An unbounded stream of
// them must still allow the timer to wake main and the process to exit.
func TestWorkerFileConversionProgress(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("syscall";"time")
func worker(started chan<- int) {
 fd,e:=syscall.Open("x\x00",syscall.O_RDONLY,0)
 if fd!=0||e!=syscall.EINVAL{started<-0;return}
 started<-1
 for {
  fd,e=syscall.Open("x\x00",syscall.O_RDONLY,0)
  if fd!=0||e!=syscall.EINVAL{println("unexpected open");return}
 }
}
func main(){
 started:=make(chan int)
 go worker(started)
 if <-started!=1{return}
 time.Sleep(2*time.Millisecond)
 println("ok")
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		checkLoopPoll(t, dir, false)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		out, err := testenv.CommandContext(t, ctx, filepath.Join(dir, "app")).CombinedOutput()
		cancel()
		if err != nil || string(out) != "ok\n" {
			t.Fatalf("%v: %v %q", flags, err, out)
		}
	}
}
