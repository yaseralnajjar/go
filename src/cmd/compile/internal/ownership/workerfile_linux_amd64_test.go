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

// Repeated short operations on the same G must hand back the helper
// and buffer every time, including after an error. Account for all
// mappings after shutdown and fail closed if clone fails.
func TestWorkerFileReuse(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func work(c chan int){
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
func main(){
	c:=make(chan int)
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
		if readErr != nil || bytes.Count(log, []byte("clone(")) != 1 {
			t.Fatalf("want one helper start: %v %s", readErr, log)
		}
		if fail {
			exit, ok := err.(*exec.ExitError)
			if !ok || exit.ExitCode() != 2 || len(out) != 0 || !strings.Contains(string(log), "EAGAIN") {
				t.Fatalf("want failure before descriptor access: %v %q %s", err, out, log)
			}
		} else if err != nil || string(out) != "32\n" {
			t.Fatalf("worker: %v %q", err, out)
		}
	}
}
