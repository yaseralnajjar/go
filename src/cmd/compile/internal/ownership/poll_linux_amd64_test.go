// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"internal/testenv"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Each worker owns a distinct event buffer. Exercise every nonblocking
// operation, including failure paths, while peers are runnable. A call
// must run exactly once without consuming a blocking helper.
func TestImmediatePoll(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("syscall";"sync")
func wait(ep int,n int) int {
 var p [2]int
 if e:=syscall.Pipe2(p[:],-1);e!=syscall.EINVAL{return 0}
 if _,e:=syscall.Socket(-1,syscall.SOCK_STREAM,0);e==nil{return 0}
 if _,e:=syscall.Socketpair(-1,syscall.SOCK_STREAM,0);e==nil{return 0}
 if _,e:=syscall.Getsockname(-1);e!=syscall.EBADF{return 0}
 if _,e:=syscall.Getpeername(-1);e!=syscall.EBADF{return 0}
 if _,e:=syscall.EpollCreate1(-1);e!=syscall.EINVAL{return 0}
 var event syscall.EpollEvent
 if e:=syscall.EpollCtl(-1,syscall.EPOLL_CTL_ADD,0,&event);e!=syscall.EBADF{return 0}
 events:=make([]syscall.EpollEvent,513)
 events[512].Fd=-1
 var tv syscall.Timeval
 for range n{
   k,e:=syscall.EpollWait(ep,events[:512],0)
   if k!=0||e!=nil{return 0}
   m,w:=syscall.Select(0,nil,nil,nil,&tv)
   if m!=0||w!=nil{return 0}
 }
 if events[512].Fd!=-1{return 0}
 return n
}
func main(){
 ep,e:=syscall.EpollCreate(1)
 if e!=nil{return}
 c:=make(chan int,8)
 var wg sync.WaitGroup
 for range 8{wg.Go(func(){c<-wait(ep,32)})}
 n:=wait(ep,32)
 wg.Wait()
 close(c)
 for k:=range c{n+=k}
 syscall.Close(ep)
 println(n)
}`)
	checkProfiles(t, dir, "288\n")
	t.Run("trace", func(t *testing.T) {
		requireWorkerTrace(t)
		for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
			if out, err := build(t, dir, flags...); err != nil {
				t.Fatalf("build %v: %v\n%s", flags, err, out)
			}
			for _, procs := range []string{"1", "4"} {
				t.Setenv("GOMAXPROCS", procs)
				path := filepath.Join(t.TempDir(), "trace")
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				out, err := testenv.CommandContext(t, ctx, "strace", "-f", "-qq", "-e", "trace=clone,pipe2,socket,socketpair,getsockname,getpeername,epoll_create1,epoll_ctl,epoll_wait,select", "-o", path, filepath.Join(dir, "app")).CombinedOutput()
				cancel()
				if err != nil || string(out) != "288\n" {
					t.Fatalf("%v GOMAXPROCS=%s: %v %q", flags, procs, err, out)
				}
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				for call, want := range map[string]int{
					"clone(": 0, "pipe2(": 9, "socket(": 9, "socketpair(": 9,
					"getsockname(": 9, "getpeername(": 9, "epoll_create1(": 10, "epoll_ctl(": 9,
					"epoll_wait(": 288, "select(": 288,
				} {
					if got := bytes.Count(data, []byte(call)); got != want {
						t.Errorf("%v GOMAXPROCS=%s: %s count %d, want %d", flags, procs, call, got, want)
					}
				}
			}
		}
	})
}

// A single readable socket is armed one event at a time. The first
// waiter to consume an edge disarms the descriptor. Everyone else must
// go back to waiting with their own output vector still intact.
func TestSharedReadiness(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("syscall";"time")
func wait(ep int, c chan int) {
 events:=make([]syscall.EpollEvent,513)
 events[512].Fd=-1
 for {
  n,e:=syscall.EpollWait(ep,events[:512],-1)
  if e==syscall.EINTR{continue}
  if n!=1||e!=nil||events[512].Fd!=-1{c<-0;return}
  c<-int(events[0].Fd)
  return
 }
}
func main(){
 pair,e:=syscall.Socketpair(syscall.AF_UNIX,syscall.SOCK_STREAM,0)
 if e!=nil{return}
 ep,x:=syscall.EpollCreate(1)
 if x!=nil{return}
 if n,err:=syscall.Write(pair[1],[]byte{1});n!=1||err!=nil{return}
 c:=make(chan int)
 for range 8{go wait(ep,c)}
 time.Sleep(5*time.Millisecond)
 op:=syscall.EPOLL_CTL_ADD
 for i:=1;i<=8;i++{
  var event syscall.EpollEvent
  event.Events=syscall.EPOLLIN|syscall.EPOLLONESHOT
  event.Fd=int32(i)
  if err:=syscall.EpollCtl(ep,op,pair[0],&event);err!=nil{return}
  if <-c!=i{return}
  op=syscall.EPOLL_CTL_MOD
 }
 syscall.Close(ep)
 syscall.Close(pair[0])
 syscall.Close(pair[1])
 println("ok")
}`)
	t.Setenv("GOMAXPROCS", "1")
	checkProfiles(t, dir, "ok\n")
	t.Run("trace", func(t *testing.T) {
		requireWorkerTrace(t)
		path := filepath.Join(t.TempDir(), "trace")
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		out, err := testenv.CommandContext(t, ctx, "strace", "-f", "-qq", "-e", "trace=clone,epoll_wait,ppoll", "-o", path, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil || string(out) != "ok\n" {
			t.Fatalf("run: %v %q", err, out)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte("clone(")) || !bytes.Contains(data, []byte("ppoll(")) || bytes.Count(data, []byte("epoll_wait(")) < 8 {
			t.Fatalf("expected shared readiness without helpers:\n%s", data)
		}
	})
}

// Share an epoll descriptor between select and epoll_wait. A second
// descriptor has only exception and read interests. Readiness on one
// must not be delivered to the other or overwrite an ignored word.
func TestReadinessMasks(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("syscall";"time")
func wait(ep,fd int,c chan int){
 for {
  var r,x syscall.FdSet
  r.Bits[0]=1<<uint(ep)|1<<uint(fd)
  x.Bits[0]=1<<uint(fd)
  r.Bits[1]=73
  var tv syscall.Timeval
  tv.Sec=5
  n,e:=syscall.Select(64,&r,nil,&x,&tv)
  if e==syscall.EINTR{continue}
  if e!=nil||n!=1||tv.Sec<0||tv.Sec>5||tv.Usec<0||tv.Usec>=1000000||r.Bits[0]!=1<<uint(ep)||x.Bits[0]!=0||r.Bits[1]!=73 {c<-0;return}
  c<-1
  return
 }
}
func arm(ep,fd int,c chan int){
 time.Sleep(20*time.Millisecond)
 var event syscall.EpollEvent
 event.Events=syscall.EPOLLOUT
 event.Fd=23
 if err:=syscall.EpollCtl(ep,syscall.EPOLL_CTL_ADD,fd,&event);err!=nil{c<-0;return}
 c<-1
}
func main(){
 pair,e:=syscall.Socketpair(syscall.AF_UNIX,syscall.SOCK_STREAM,0)
 if e!=nil{return}
 ep,x:=syscall.EpollCreate(1)
 if x!=nil||ep>=64||pair[0]>=64{return}
 c:=make(chan int,9)
 for range 8{go wait(ep,pair[0],c)}
 go arm(ep,pair[0],c)
 events:=make([]syscall.EpollEvent,1)
 for {
  n,err:=syscall.EpollWait(ep,events,5000)
  if err==syscall.EINTR{continue}
  if n!=1||err!=nil||events[0].Fd!=23{return}
  break
 }
 total:=0
 for range 9{total+=<-c}
 syscall.Close(ep)
 syscall.Close(pair[0])
 syscall.Close(pair[1])
 println(total)
}`)
	t.Setenv("GOMAXPROCS", "1")
	checkProfiles(t, dir, "9\n")
	t.Run("trace", func(t *testing.T) {
		requireWorkerTrace(t)
		path := filepath.Join(t.TempDir(), "trace")
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		out, err := testenv.CommandContext(t, ctx, "strace", "-f", "-qq", "-e", "trace=clone,select,epoll_wait,ppoll", "-o", path, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil || string(out) != "9\n" {
			t.Fatalf("run: %v %q", err, out)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte("clone(")) || !bytes.Contains(data, []byte("POLLPRI")) || !bytes.Contains(data, []byte("], 2, ")) || bytes.Contains(data, []byte("], 3, ")) {
			t.Fatalf("expected two distinct descriptors without helpers:\n%s", data)
		}
	})
}

// Closing the last writer makes EOF readable for all the waiters.
// A shared hangup must not turn their probes into blocking selects.
func TestReadinessHangup(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"

func wait(fd int, started, done chan int) {
	started <- 1
	for {
		var r, x syscall.FdSet
		r.Bits[0] = 1 << uint(fd)
		x.Bits[0] = r.Bits[0]
		var tv syscall.Timeval
		tv.Sec = 5
		n, err := syscall.Select(64, &r, nil, &x, &tv)
		if err == syscall.EINTR { continue }
		if err != nil || n != 1 || r.Bits[0] != 1 << uint(fd) || x.Bits[0] != 0 {
			done <- 0
			return
		}
		done <- 1
		return
	}
}

func main() {
	var p [2]int
	if syscall.Pipe(p[:]) != nil || p[0] >= 64 { return }
	started := make(chan int, 32)
	done := make(chan int, 32)
	for range 32 { go wait(p[0], started, done) }
	for range 32 { <-started }
	if syscall.Close(p[1]) != nil { return }
	n := 0
	for range 32 { n += <-done }
	syscall.Close(p[0])
	println(n)
}`)
	t.Setenv("GOMAXPROCS", "1")
	checkProfiles(t, dir, "32\n")
	t.Run("trace", func(t *testing.T) {
		requireWorkerTrace(t)
		t.Setenv("GOMAXPROCS", "1")
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		path := filepath.Join(t.TempDir(), "trace")
		out, err := testenv.CommandContext(t, ctx, "strace", "-f", "-qq", "-e", "trace=ppoll,select", "-o", path, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil || string(out) != "32\n" {
			t.Fatalf("run: %v %q", err, out)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(data, []byte("POLLHUP")) {
			t.Fatalf("missing hangup in trace:\n%s", data)
		}
		for line := range bytes.Lines(data) {
			if bytes.Contains(line, []byte("select(")) && !bytes.Contains(line, []byte("{tv_sec=0, tv_usec=0}")) {
				t.Fatalf("unexpected blocking select: %s", line)
			}
		}
	})
}

// Empty sets still have deadlines. After expiration, an invalid descriptor
// must report the kernel error without destroying the input mask.
func TestReadinessSetTimeout(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func wait(c chan int){
 var tv syscall.Timeval
 tv.Usec=5000
 var r syscall.FdSet
 r.Bits[2]=7
 for {
  n,e:=syscall.Select(127,&r,nil,nil,&tv)
  if e==syscall.EINTR {continue}
  if n!=0||e!=nil||tv.Sec!=0||tv.Usec!=0||r.Bits[2]!=7 {c<-0;return}
  break
 }
 tv.Sec=1
 tv.Usec=0
 r.Bits[0]=1<<62
 n,e:=syscall.Select(63,&r,nil,nil,&tv)
 if n!= -1||e!=syscall.EBADF||r.Bits[0]!=1<<62{c<-0;return}
 c<-1
}
func main(){
 c:=make(chan int,8)
 for range 8 {go wait(c)}
 total:=0
 for range 8 {total+=<-c}
 println(total)
}`)
	checkProfiles(t, dir, "8\n")
}

// Main and a worker wait on different interest lists. Only one is
// ready on each wake. A second timer must still run while main waits.
func TestReadinessDeadlines(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("syscall";"time")
func register(fd,first,second int,c chan int){
 var event syscall.EpollEvent
 event.Events=syscall.EPOLLIN
 event.Fd=11
 time.Sleep(2*time.Millisecond)
 if e:=syscall.EpollCtl(first,syscall.EPOLL_CTL_ADD,fd,&event);e!=nil{return}
 if <-c!=11{return}
 event.Fd=12
 time.Sleep(time.Millisecond)
 syscall.EpollCtl(second,syscall.EPOLL_CTL_ADD,fd,&event)
}
func wait(ep int) int{
 events:=make([]syscall.EpollEvent,513)
 for {
 n,e:=syscall.EpollWait(ep,events,-2)
 if e==syscall.EINTR{continue}
 if n!=1||e!=nil{return -1}
 return int(events[0].Fd)
 }
}
func main(){
 pair,e:=syscall.Socketpair(syscall.AF_UNIX,syscall.SOCK_STREAM,0)
 if e!=nil{return}
 p,x:=syscall.EpollCreate(1)
 if x!=nil{return}
 q,y:=syscall.EpollCreate(1)
 if y!=nil{return}
 if n,err:=syscall.Write(pair[1],[]byte{1});n!=1||err!=nil{return}
 c:=make(chan int)
 go register(pair[0],p,q,c)
 go func(){c<-wait(p)}()
 if wait(q)==12{println("ok")}
 syscall.Close(p)
 syscall.Close(q)
 syscall.Close(pair[0])
 syscall.Close(pair[1])
}
`)
	t.Setenv("GOMAXPROCS", "1")
	checkProfiles(t, dir, "ok\n")
}

// Keep main runnable until distinct waiters report both readiness and
// expiration. A scheduler that retries only when idle cannot finish.
func TestReadinessUnderLoad(t *testing.T) {
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		t.Fatal(err)
	}
	if limit.Cur < 64 {
		t.Skip("need descriptors for 32 simultaneous waits")
	}
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func wait(i int, ready, done chan int){
 ep,e:=syscall.EpollCreate(1)
 if e!=nil{return}
 defer syscall.Close(ep)
 b:=make([]syscall.EpollEvent,1)
 timeout:=10
 if i%2==0{timeout=-1;ready<-ep}
 for {
  n,x:=syscall.EpollWait(ep,b,timeout)
  if x==syscall.EINTR{continue}
  if x!=nil{done<-0;return}
  if timeout<0 && n==1 && b[0].Fd==7 {done<-1;return}
  if timeout>0 && n==0 {done<-1;return}
  done<-0
  return
 }
}
func main(){
 pair,e:=syscall.Socketpair(syscall.AF_UNIX,syscall.SOCK_STREAM,0)
 if e!=nil{return}
 defer syscall.Close(pair[0])
 defer syscall.Close(pair[1])
 ready:=make(chan int,16)
 done:=make(chan int,32)
 for i:=range 32{go wait(i,ready,done)}
 var fds [16]int
 for i:=range 16{fds[i]=<-ready}
 var event syscall.EpollEvent
 event.Events=syscall.EPOLLOUT
 event.Fd=7
 for i:=range 16{
  if syscall.EpollCtl(fds[i],syscall.EPOLL_CTL_ADD,pair[0],&event)!=nil{return}
 }
 n:=0
 for n<32{
  select{
  case v:=<-done:
   if v!=1{return}
   n++
  default:
  }
 }
 println("ok")
}`)
	t.Setenv("GOMAXPROCS", "1")
	checkProfiles(t, dir, "ok\n")
}

// The kernel must validate each call before the scheduler waits for
// readiness. In particular an empty pipe is not an epoll descriptor.
func TestReadinessValidation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func check(ep,fd int,c chan int){
 events:=make([]syscall.EpollEvent,1)
 n,e:=syscall.EpollWait(ep,events[:0],-1)
 m,x:=syscall.EpollWait(fd,events,-1)
 if n==-1&&m==-1&&e==syscall.EINVAL&&x==syscall.EINVAL{c<-1;return}
 c<-0
}
func main(){
 var f [2]int
 if e:=syscall.Pipe(f[:]);e!=nil{return}
 p,err:=syscall.EpollCreate(1)
 if err!=nil{return}
 c:=make(chan int)
 go check(p,f[0],c)
 if <-c==1{println("ok")}
 syscall.Close(p)
 syscall.Close(f[0])
 syscall.Close(f[1])
}`)
	checkProfiles(t, dir, "ok\n")
}

// Returning from main retires the queue without dispatching callers.
// Use enough waiters to span several worker blocks.
func TestReadinessShutdown(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("syscall";"time")
func block(ep int,c chan int){
 events:=make([]syscall.EpollEvent,513)
 for{
  n,e:=syscall.EpollWait(ep,events,-1)
  if e==syscall.EINTR{continue}
  println("continued",n)
  c<-n
  return
 }
}
func main(){
 p,e:=syscall.EpollCreate(1)
 if e!=nil{return}
 c:=make(chan int)
 for range 65{go block(p,c)}
 time.Sleep(10*time.Millisecond)
 println("exit")
}`)
	t.Setenv("GOMAXPROCS", "1")
	checkProfiles(t, dir, "exit\n")
}

// Several deadlines share one descriptor. Finishing a short wait must
// leave every longer wait armed, including main's. No thread should
// have to sleep on behalf of an individual worker.
func TestReadinessTimeouts(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("syscall"; "time")
func wait(ep, ms int) int {
 events:=make([]syscall.EpollEvent,2)
 events[1].Fd=47
 for{
  n,e:=syscall.EpollWait(ep,events[:1],ms)
  if e==syscall.EINTR{continue}
  if n!=0||e!=nil||events[1].Fd!=47{return 0}
  return 1
 }
}
func worker(ep,ms int,done chan int){done<-wait(ep,ms)}
func main(){
 ep,e:=syscall.EpollCreate(1)
 if e!=nil{return}
 done:=make(chan int,8)
 for i:=range 8{go worker(ep,5+5*i,done)}
 time.Sleep(time.Millisecond)
 n:=wait(ep,20)
 for range 8{n+=<-done}
 syscall.Close(ep)
 println(n)
}`)
	t.Setenv("GOMAXPROCS", "1")
	checkProfiles(t, dir, "9\n")
	t.Run("trace", func(t *testing.T) {
		requireWorkerTrace(t)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		path := filepath.Join(t.TempDir(), "trace")
		start := time.Now()
		out, err := testenv.CommandContext(t, ctx, "strace", "-f", "-qq", "-e", "trace=clone,epoll_wait,ppoll", "-o", path, filepath.Join(dir, "app")).CombinedOutput()
		if elapsed := time.Since(start); err != nil || string(out) != "9\n" || elapsed < 40*time.Millisecond {
			t.Fatalf("run in %v: %v %q", elapsed, err, out)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte("clone(")) || !bytes.Contains(data, []byte("ppoll(")) || bytes.Count(data, []byte("epoll_wait(")) != 18 {
			t.Fatalf("want one initial and one final probe per waiter without helpers:\n%s", data)
		}
	})
}

// Span several worker blocks and poll above FD_SETSIZE. A level-triggered
// event stays readable while every waiter checks its own event buffer.
func readinessVector(t testing.TB, messages int) (string, int) {
	t.Helper()
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		t.Fatal(err)
	}
	if limit.Cur < 257 {
		t.Skip("ppoll requires a file limit of at least the number of waiters")
	}
	fd := 4096
	if limit.Cur <= uint64(fd) {
		fd = 64
	}
	dir := setup(t)
	write(t, dir, "main.go", fmt.Sprintf(`package main
import ("syscall";"time")
const high=%d
const messages=%d
func sender(c chan int){for i:=range messages{c<-i}}
func worker(ep int,ready,c chan int){
 events:=make([]syscall.EpollEvent,2)
 events[1].Fd=37
 ready<-1
 for{
  n,e:=syscall.EpollWait(ep,events[:1],5000)
  if e==syscall.EINTR{continue}
  if n==1&&e==nil&&events[0].Fd==41&&events[1].Fd==37{c<-1}else{c<-0}
  return
 }
}
func main(){
 pair,e:=syscall.Socketpair(syscall.AF_UNIX,syscall.SOCK_STREAM,0)
 if e!=nil{return}
 ep,x:=syscall.EpollCreate(1)
 if x!=nil{return}
 if err:=syscall.Dup2(ep,high);err!=nil{return}
 syscall.Close(ep)
 ready:=make(chan int,257)
 c:=make(chan int,257)
 for range 257{go worker(high,ready,c)}
 for range 257{<-ready}
 time.Sleep(10*time.Millisecond)
 traffic:=make(chan int)
 go sender(traffic)
 for i:=range messages{if <-traffic!=i{return}}
 var event syscall.EpollEvent
 event.Events=syscall.EPOLLOUT
 event.Fd=41
 if err:=syscall.EpollCtl(high,syscall.EPOLL_CTL_ADD,pair[0],&event);err!=nil{return}
 total:=0
 for range 257{total+=<-c}
 syscall.Close(high)
 syscall.Close(pair[0])
 syscall.Close(pair[1])
 println(total)
}`, fd, messages))
	t.Setenv("GOMAXPROCS", "1")
	return dir, fd
}

// Keep the vector full while unrelated channel transfers force the
// scheduler to probe it. Include startup and the final wake in each run.
func BenchmarkReadinessVector(b *testing.B) {
	const messages = 12000
	dir, _ := readinessVector(b, messages)
	if out, err := build(b, dir, "-ownership"); err != nil {
		b.Fatalf("build: %v\n%s", err, out)
	}
	app := filepath.Join(dir, "app")
	for b.Loop() {
		if out, err := testenv.Command(b, app).CombinedOutput(); err != nil || string(out) != "257\n" {
			b.Fatalf("run: %v %q", err, out)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/(float64(b.N)*messages), "ns/message")
}

func TestReadinessVector(t *testing.T) {
	dir, fd := readinessVector(t, 8)
	checkProfiles(t, dir, "257\n")
	t.Run("trace", func(t *testing.T) {
		requireWorkerTrace(t)
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		path := filepath.Join(t.TempDir(), "trace")
		out, err := testenv.CommandContext(t, ctx, "strace", "-f", "-qq", "-e", "trace=clone,ppoll", "-o", path, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil || string(out) != "257\n" {
			t.Fatalf("run: %v %q", err, out)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte("clone(")) || !bytes.Contains(data, []byte(fmt.Sprintf("ppoll([{fd=%d,", fd))) || !bytes.Contains(data, []byte("], 1, ")) || bytes.Contains(data, []byte("}, {fd=")) {
			t.Fatalf("missing shared wait on high descriptor or unexpected helper (%d bytes of trace)", len(data))
		}
	})
}

// Cross the 1025-waiter inline boundary, remove every other
// registration, then grow again. Reusing an entry from the old queue
// can wake the wrong set or leave a ready waiter asleep.
func TestReadinessRegroup(t *testing.T) {
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		t.Fatal(err)
	}
	if limit.Cur < 160 {
		t.Skip("ppoll requires a file limit of at least the number of waiters")
	}
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("syscall";"time")
func wait(i,a,other int, started, done chan int){
 ep:=a
 if i%2!=0{ep=other}
 b:=make([]syscall.EpollEvent,1)
 started<-1
 for{
  n,e:=syscall.EpollWait(ep,b,5000)
  if e==syscall.EINTR{continue}
  if n==1&&e==nil{done<-int(b[0].Fd)}else{done<-0}
  return
 }
}
func signal(ep,fd,token int)bool{
 var event syscall.EpollEvent
 event.Fd=int32(token)
 event.Events=syscall.EPOLLOUT
 return syscall.EpollCtl(ep,syscall.EPOLL_CTL_ADD,fd,&event)==nil
}
func main(){
 pair,e:=syscall.Socketpair(syscall.AF_UNIX,syscall.SOCK_STREAM,0)
 if e!=nil{return}
 defer syscall.Close(pair[0])
 defer syscall.Close(pair[1])
 a,x:=syscall.EpollCreate(1)
 b,y:=syscall.EpollCreate(1)
 c,z:=syscall.EpollCreate(1)
 if x!=nil||y!=nil||z!=nil{return}
 defer syscall.Close(a)
 defer syscall.Close(b)
 defer syscall.Close(c)
 started:=make(chan int,1100)
 done:=make(chan int,1100)
 for i:=range 1100{go wait(i,a,b,started,done)}
 for range 1100{<-started}
 time.Sleep(5*time.Millisecond)
 if !signal(a,pair[0],11){return}
 for range 550{if <-done!=11{return}}
 for range 550{go wait(0,c,c,started,done)}
 for range 550{<-started}
 time.Sleep(5*time.Millisecond)
 if !signal(c,pair[0],33){return}
 for range 550{if <-done!=33{return}}
 if !signal(b,pair[1],22){return}
 for range 550{if <-done!=22{return}}
 println("ok")
}`)
	t.Setenv("GOMAXPROCS", "1")
	checkProfiles(t, dir, "ok\n")
}

// Main cannot finish its blocking read until both kinds of wait
// have expired. Empty select masks contribute only deadlines, and
// every epoll waiter shares the same descriptor. Only the read and
// its matching write need helpers, regardless of the waiter count.
func TestReadinessMixed(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import "syscall"

func reader(fd int) int {
 p:=make([]byte,512)
 for {
  n,e:=syscall.Read(fd,p)
  if e==syscall.EINTR{continue}
  if e!=nil||n!=1{return 0}
  return int(p[0])
 }
}
func wait(ep int, i int, c chan int){
 if i%2==0 {
  events:=make([]syscall.EpollEvent,513)
  for{
   n,e:=syscall.EpollWait(ep,events,40)
   if e==syscall.EINTR{continue}
   if n!=0||e!=nil{c<-0;return}
   break
  }
 }else{
  var tv syscall.Timeval
  tv.Usec=40000
  for{
   n,e:=syscall.Select(0,nil,nil,nil,&tv)
   if e==syscall.EINTR{continue}
   if n!=0||e!=nil||tv.Usec!=0{c<-0;return}
   break
  }
 }
 c<-1
}
func finish(fd int,c chan int){
 total:=0
 for range 16{total+=<-c}
 syscall.Write(fd,[]byte{byte(total)})
}
func main(){
 pair,e:=syscall.Socketpair(syscall.AF_UNIX,syscall.SOCK_STREAM,0)
 if e!=nil{return}
 ep,x:=syscall.EpollCreate(1)
 if x!=nil{return}
 c:=make(chan int,16)
 for i:=range 16{go wait(ep,i,c)}
 go finish(pair[1],c)
 println(reader(pair[0]))
 syscall.Close(ep)
 syscall.Close(pair[0])
 syscall.Close(pair[1])
}`)
	t.Setenv("GOMAXPROCS", "1")
	checkProfiles(t, dir, "16\n")
	t.Run("trace", func(t *testing.T) {
		requireWorkerTrace(t)
		path := filepath.Join(t.TempDir(), "trace")
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		out, err := testenv.CommandContext(t, ctx, "strace", "-f", "-qq", "-e", "trace=clone,ppoll,epoll_wait,select", "-o", path, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil || string(out) != "16\n" {
			t.Fatalf("run: %v %q", err, out)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Count(data, []byte("clone(")) > 2 || !bytes.Contains(data, []byte("ppoll(")) {
			t.Fatalf("expected shared waits and at most two helpers:\n%s", data)
		}
	})
}

// Keep one descriptor wait and one independent blocking read pending.
// Neither side can rescue a missed wake. The parent withholds each byte
// until the other result has arrived, alternating the first event.
func TestReadinessWake(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import "syscall"

func read(fd int) int {
 b := make([]byte, 1)
 for {
  n, err := syscall.Read(fd, b)
  if err == syscall.EINTR { continue }
  if n != 1 || err != nil { return -1 }
  return int(b[0])
 }
}

func block(c chan int) {
 for range 32 { c <- read(3) }
}

func wait(ep int, c chan int) {
 events := make([]syscall.EpollEvent, 1)
 for i := 0; i < 32; {
  n, err := syscall.EpollWait(ep, events, -1)
  if err == syscall.EINTR { continue }
  if n != 1 || err != nil || events[0].Fd != 19 { c <- -2; return }
  c <- read(0)
  i++
 }
}

func main() {
 ep, err := syscall.EpollCreate(1)
 if err != nil { return }
 var event syscall.EpollEvent
 event.Fd = 19
 event.Events = syscall.EPOLLIN
 if syscall.EpollCtl(ep, syscall.EPOLL_CTL_ADD, 0, &event) != nil { return }
 c := make(chan int, 2)
 go block(c)
 go wait(ep, c)
 for range 64 {
  n := <-c
  println(n)
 }
 syscall.Close(ep)
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, procs := range []string{"1", "4"} {
			t.Run(fmt.Sprintf("%v/P%s", flags, procs), func(t *testing.T) {
				t.Setenv("GOMAXPROCS", procs)
				checkReadinessWake(t, filepath.Join(dir, "app"))
			})
		}
	}
}

func checkReadinessWake(t *testing.T, app string) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := testenv.CommandContext(t, ctx, app)
	var writers [2]*os.File
	for i := range writers {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		defer w.Close()
		if i == 0 {
			cmd.Stdin = r
		} else {
			cmd.ExtraFiles = []*os.File{r}
		}
		writers[i] = w
	}
	pipe, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if t.Failed() {
			cancel()
		}
		if err := cmd.Wait(); err != nil && !t.Failed() {
			t.Fatal(err)
		}
	}()
	lines := bufio.NewReader(pipe)
	for i := range 32 {
		// Let the scheduler sleep on some rounds and race entry on others.
		if i%8 < 2 {
			time.Sleep(5 * time.Millisecond)
		}
		for j := range 2 {
			index := (i + j) % 2
			value := byte(2*i + index + 1)
			if _, err := writers[index].Write([]byte{value}); err != nil {
				t.Fatal(err)
			}
			line, err := lines.ReadString('\n')
			if err != nil || line != fmt.Sprintln(value) {
				t.Fatalf("round %d pipe %d: got %q, %v, want %d", i, index, line, err, value)
			}
		}
	}
	if line, err := lines.ReadString('\n'); line != "" || err != io.EOF {
		t.Fatalf("trailing output %q, %v", line, err)
	}
}
