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

// Main waits on a separate channel. The second worker can receive,
// change and send a message without returning to the scheduler. A
// selector on unrelated channels must not force a scheduler handoff.
func TestParallelBufferTransfer(t *testing.T) {
	requireWorkerTrace(t)
	for _, tc := range []struct{ name, elem, put, move, check string }{
		{"scalar", "int", "q<-41", "v:=<-q;q<-v+1", "x!=42"},
		{"status", "int", "q<-41", "v,ok:=<-q;if !ok{return};q<-v+1", "x!=42"},
		{"pointer", "*int", "p:=new(41);q<-p", "v:=<-q;*v++;q<-v", "*x!=42"},
		{"pointer status", "*int", "p:=new(41);q<-p", "v,ok:=<-q;if !ok{return};*v++;q<-v", "*x!=42"},
	} {
		for _, selecting := range []bool{false, true} {
			name, wait := tc.name, "<-done"
			if selecting {
				name += "/select"
				wait = "select{case <-done:case <-idle:return}"
			}
			t.Run(name, func(t *testing.T) {
				dir := setup(t)
				write(t, dir, "main.go", parallelProgram+`
func work(q chan `+tc.elem+`,done, idle chan int,n int){
	for i:=range iterations{n+=i}
	if n==totalWork{return}
	`+tc.move+`
	println("moved")
	done<-n
}
func main(){
	q:=make(chan `+tc.elem+`,1)
	done:=make(chan int)
	idle:=make(chan int)
	`+tc.put+`
	for i:=range 2{go work(q,done,idle,i)}
	`+wait+`
	x:=<-q
	if `+tc.check+`{return}
	println("pass")
}`)
				checkTransferThread(t, dir, false)
			})
		}
	}
}

// Main has a pending receive on the very ring the helper would
// otherwise use. Both arms must detach before the transfer resumes.
func TestParallelBufferSelectWaiter(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	write(t, dir, "main.go", parallelProgram+`func send(c chan *int, done chan int,n int){
    for i:=range iterations{n+=i}
    if n==totalWork{return}
    p:=new(n)
    c<-p
    println("moved")
    done<-n
}
func main(){
    c:=make(chan *int,2)
    done:=make(chan int)
    for i:=range 2{go send(c,done,i)}
    n:=0
    select{
    case p:=<-c:n=*p
    case v:=<-c:n=*v
    }
    x:=<-done
    if n==totalWork+1 && x==n && len(c)==0{println("pass")}
}`)
	checkTransferThread(t, dir, true)
}

func checkTransferThread(t *testing.T, dir string, wantPrimary bool) {
	t.Helper()
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		app := filepath.Join(dir, "app")
		trace := filepath.Join(t.TempDir(), "batch")
		out, err := testenv.Command(t, "strace", "-ff", "-qq", "-e", "trace=clone,write,exit,exit_group", "-o", trace, app).CombinedOutput()
		if err != nil || string(out) != "moved\npass\n" {
			t.Fatalf("run: %v %q", err, out)
		}
		files, err := filepath.Glob(trace + ".*")
		if err != nil || len(files) != 2 {
			t.Fatalf("threads: %v %q", err, files)
		}
		for _, path := range files {
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			primary := strings.Contains(string(b), "exit_group(")
			if strings.Contains(string(b), "moved") != (primary == wantPrimary) {
				t.Fatalf("wrong transfer thread: %s", b)
			}
		}
	}
}

func TestParallelBufferWork(t *testing.T) {
	for _, name := range []string{"threadbuf", "threadrelay"} {
		t.Run(name, func(t *testing.T) {
			dir := setup(t)
			src, err := os.ReadFile(filepath.Join("testdata", "bench", name, "main.go"))
			if err != nil {
				t.Fatal(err)
			}
			write(t, dir, "main.go", string(src))
			checkProfiles(t, dir, "ok\n")
			requireWorkerTrace(t)
			if out, err := build(t, dir, "-ownership"); err != nil {
				t.Fatalf("build: %v %s", err, out)
			}
			app := filepath.Join(dir, "app")
			for _, inject := range []string{"1", "2", "3", "1+"} {
				if out, err := testenv.Command(t, "strace", "-f", "-qq", "-o", os.DevNull, "-e", "inject=clone:error=EAGAIN:when="+inject, app).CombinedOutput(); err != nil || string(out) != "ok\n" {
					t.Fatalf("clone failure %s: %v %q", inject, err, out)
				}
			}
		})
	}
}

// Main already has a receive queued on a channel with free buffer
// space. The sender must satisfy that waiter before trying the ring.
func TestParallelBufferWaiter(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", parallelProgram+`
func send(c chan *int,n int){
	for i:=range iterations{n+=i}
	if n==totalWork{return}
	p:=new(n)
	c<-p
}
func main(){
	c:=make(chan *int,2)
	for i:=range 2{go send(c,i)}
	p:=<-c
	if *p==totalWork+1 && len(c)==0{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}
