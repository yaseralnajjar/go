// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"internal/testenv"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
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

// Withhold input until each group has started its reads. The number
// of helpers should depend on the peak simultaneous calls, even when
// that exceeds the small reserve retained across worker generations.
func TestWorkerFileBursts(t *testing.T) {
	requireWorkerTrace(t)
	for _, readers := range []int{3, 9} {
		t.Run(strconv.Itoa(readers), func(t *testing.T) { testWorkerFileBursts(t, readers) })
	}
}

func testWorkerFileBursts(t *testing.T, readers int) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
const readers = `+strconv.Itoa(readers)+`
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
 ready:=make(chan int,readers)
 done:=make(chan int)
 for range readers{go reader(start,ready,done)}
 total:=0
 for range 6{
  for range readers{start<-1}
  for range readers{<-ready}
  println("ready")
  for range readers{n:=<-done;total+=n}
 }
 println(total)
}`)
	checkWorkerBursts(t, dir, readers, readers)
}

// Eight workers alternate between parallel computations and blocking
// reads. The first compute helper is reserved for main during I/O. All
// other mapped helpers can change roles after their results are taken.
// Separate inventories need twelve threads for the first round alone.
func TestWorkerThreadInventory(t *testing.T) {
	requireWorkerTrace(t)
	t.Setenv("GOMAXPROCS", "8")
	dir := setup(t)
	const readers = 8
	write(t, dir, "main.go", `package main
import "syscall"

const (
 readers=8
 iterations=1<<20
)
func worker(start,ready,done chan int, i int){
 p:=make([]byte,1)
 for range 6 {
  n:=i
  for j:=range iterations{n+=j}
  if n!=iterations*(iterations-1)/2+i{return}
  <-start
  ready<-1
  n,e:=syscall.Read(0,p)
  if e!=nil||n!=1{return}
  done<-int(p[0])
 }
}
func main(){
 start:=make(chan int)
 ready:=make(chan int,readers)
 done:=make(chan int)
 for i:=range readers{go worker(start,ready,done,i)}
 sum:=0
 for range 6 {
  for range readers{start<-1}
  for range readers{<-ready}
  println("ready")
  for range readers{n:=<-done;sum+=n}
 }
 println(sum)
}`)
	checkWorkerBursts(t, dir, readers, readers+1)
}

func checkWorkerBursts(t *testing.T, dir string, readers, threads int) {
	t.Helper()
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
			if _, err := io.WriteString(in, strings.Repeat("1", readers)); err != nil {
				t.Fatal(err)
			}
		}
		in.Close()
		tail, readErr := io.ReadAll(r)
		if err := cmd.Wait(); err != nil || readErr != nil || string(tail) != strconv.Itoa(6*readers*int('1'))+"\n" {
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
		if starts != threads {
			t.Fatalf("%v: started %d helpers for %d concurrent readers, want %d", flags, starts, readers, threads)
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

// The host owns the listener. The checked child receives connected TCP
// descriptors and must keep each buffer live while its worker is off
// the run queue. Do not send any bytes until the main timer has fired.
// A half-close must deliver EOF without losing the preceding reply.
func workerTCPDir(t *testing.T) string {
	t.Helper()
	dir := setup(t)
	write(t, dir, "stats/counter.go", `package stats
import "sync"
type stats struct { bytes,completed int }
type state struct { totals [2]stats }
var data=new(state)
var mu sync.RWMutex
func Add(fd,n int) {
 p:=data
 t:=&p.totals
 mu.Lock()
 t[fd&1].bytes+=n
 t[fd&1].completed++
 mu.Unlock()
}
func Snapshot(group int)(int,int) {
 t:=&data.totals
 mu.RLock()
 defer mu.RUnlock()
 r:=t[group&1]
 return r.bytes,r.completed
}
`)
	write(t, dir, "stream/echo.go", `package stream
import ("syscall";"example.org/check/stats")
func Echo(fd int) int {
 if fd<0||fd>=64{return -7}
 var timeout syscall.Timeval
 timeout.Sec=10
 if e:=syscall.SetsockoptTimeval(fd,syscall.SOL_SOCKET,syscall.SO_SNDTIMEO,&timeout);e!=nil{return -8}
 typ,err:=syscall.GetsockoptInt(fd,syscall.SOL_SOCKET,syscall.SO_TYPE)
 if err!=nil||typ!=syscall.SOCK_STREAM{return -4}
 if e:=syscall.SetsockoptInt(fd,syscall.IPPROTO_TCP,syscall.TCP_NODELAY,1);e!=nil{return -5}
 p:=make([]byte,131073)
 total:=0
 for {
  var set syscall.FdSet
  set.Bits[0]=1<<uint(fd)
  timeout.Sec=10
  timeout.Usec=0
  ready,wait:=syscall.Select(64,&set,nil,nil,&timeout)
  if wait==syscall.EINTR{continue}
  if wait!=nil||ready!=1{return -9}
  n,e:=syscall.Read(fd,p)
  if e==syscall.EINTR{continue}
  if e!=nil{return -1}
  if n==0{break}
  total+=n
  sent,err:=syscall.Write(fd,p[:n])
  if err!=nil || sent!=n{return -2}
 }
 if e:=syscall.Shutdown(fd,syscall.SHUT_WR);e!=nil{return -6}
 if err:=syscall.Close(fd);err!=nil{return -3}
 stats.Add(fd,total)
 return total
}`)
	return dir
}

func TestWorkerTCP(t *testing.T) {
	dir := workerTCPDir(t)
	write(t, dir, "main.go", `package main
import ("syscall";"time";"example.org/check/stats")
func echo(fd int,done chan int){
 p:=make([]byte,131073)
 total:=0
 for {
  n,e:=syscall.Read(fd,p)
  if e!=nil{done <- -1;return}
  if n==0{break}
  total+=n
  sent,err:=syscall.Write(fd,p[:n])
  if err!=nil || sent!=n{done <- -2;return}
 }
 if err:=syscall.Close(fd);err!=nil{done <- -3;return}
 stats.Add(fd,total)
 done<-total
}
func main(){
 done:=make(chan int,8)
 for i:=range 8 {go echo(3+i,done)}
 select {case <-done:return;case <-time.After(2*time.Millisecond):}
 println("ready")
 n:=0
 for range 8 {
  select {case x:= <-done:n+=x;case <-time.After(time.Minute):return}
 }
 even,a:=stats.Snapshot(0)
 odd,b:=stats.Snapshot(1)
 if even+odd!=n || a!=4 || b!=4{return}
 println(n)
}
`)
	runWorkerTCP(t, dir)
}

// The helper can block and owns its buffer. On return only the byte
// count and descriptor number enter the joined sequence.
func TestWorkerTCPSequence(t *testing.T) {
	for _, tc := range []struct{ name, launch string }{
		{"direct", ` for i:=range 8 {
  wg.Go(func(){
   n:=stream.Echo(3+i)
   mu.Lock()
   head=&result{3+i,n,head}
   mu.Unlock()
  })
 }
`},
		{"tree", `
 for i:=range 2 {
  wg.Go(func(){
   for j:=range 4{
    wg.Go(func(){
     n:=stream.Echo(3+4*i+j)
     mu.Lock()
     if n<0 {
      head=&result{3+4*i+j,0,head}
     } else {
      head=&result{3+4*i+j,n,head}
     }
     mu.Unlock()
    })
   }
  })
 }
`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := workerTCPDir(t)
			write(t, dir, "main.go", `package main
import ("sync";"time";"example.org/check/stats";"example.org/check/stream")
type result struct{fd,n int; next *result}
func main(){
 var mu sync.Mutex
 var wg sync.WaitGroup
 var head *result
`+tc.launch+`
 time.Sleep(2*time.Millisecond)
 println("ready")
 wg.Wait()
 total:=0
 mask:=0
 for p:=head;p!=nil;p=p.next{
  if p.n!=16384{return}
  total+=p.n
  mask|=1<<uint(p.fd)
 }
 even,a:=stats.Snapshot(0)
 odd,b:=stats.Snapshot(1)
 if mask!=2040 || even+odd!=total || a!=4 || b!=4{return}
 println(total)
}`)
			runWorkerTCP(t, dir)
		})
	}
}

// Each parent can return before its children start. Pass both range
// indices by value and close the result queue only after every echo.
func TestWorkerTCPTree(t *testing.T) {
	dir := workerTCPDir(t)
	write(t, dir, "main.go", `package main
import ("sync";"time";"example.org/check/stats";"example.org/check/stream")
func main(){
 var wg sync.WaitGroup
 out:=make(chan int,8)
 for i:=range 2{
  wg.Go(func(){
   for j:=range 4 {
    wg.Go(func(){
     n:=stream.Echo(3+i*4+j)
     out<-n
    })
   }
  })
 }
 time.Sleep(2*time.Millisecond)
 println("ready")
 wg.Wait()
 close(out)
 total:=0
 for n:=range out{
  if n!=16384{return}
  total+=n
 }
 even,a:=stats.Snapshot(0)
 odd,b:=stats.Snapshot(1)
 if even+odd!=total || a!=4 || b!=4{return}
 println(total)
}`)
	runWorkerTCP(t, dir)
}

// A parent selects a row before starting the children. It may retire
// while they are blocked in another package. Each child updates its own
// column after returning from the descriptor helper. Check every cell
// after the join, including both fields of the original shared record.
func TestWorkerTCPReborrow(t *testing.T) {
	dir := workerTCPDir(t)
	write(t, dir, "main.go", `package main
import ("sync";"time";"example.org/check/stream")
type counter struct{fd, bytes int}
type server struct{workers [2][4]counter}
func main(){
 data:=new(server)
 var wg sync.WaitGroup
 var mu sync.Mutex
 for i:=range 2{
  wg.Go(func(){
   group:=i&1
   row:=&data.workers[group]
   for j:=range 4 {
    wg.Go(func(){
     k:=j&3
     slot:=&row[k]
     count:=&slot.bytes
     fd:=3+i*4+j
     n:=stream.Echo(fd)
     mu.Lock()
     slot.fd=fd
     *count+=n
     mu.Unlock()
    })
   }
  })
 }
 time.Sleep(2*time.Millisecond)
 println("ready")
 wg.Wait()
 total:=0
 for i:=range 2{
  for j:=range 4{
   if data.workers[i][j].fd!=3+i*4+j || data.workers[i][j].bytes!=16384{return}
   total+=data.workers[i][j].bytes
  }
 }
 println(total)
}`)
	runWorkerTCP(t, dir)
}

func runWorkerTCP(t *testing.T, dir string) {
	t.Helper()
	for _, tc := range []struct {
		name  string
		flags []string
	}{
		{"ordinary", nil},
		{"ownership", []string{"-ownership"}},
		{"debug", []string{"-ownership", "-gcflags=all=-N -l"}},
	} {
		flags := tc.flags
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			deadline, _ := ctx.Deadline()
			listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			if err := listener.SetDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			cmd := testenv.CommandContext(t, ctx, filepath.Join(dir, "app"))
			var clients [8]*net.TCPConn
			for i := range clients {
				c, err := net.DialTCP("tcp4", nil, listener.Addr().(*net.TCPAddr))
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close()
				if err := c.SetDeadline(deadline); err != nil {
					t.Fatal(err)
				}
				clients[i] = c
				peer, err := listener.AcceptTCP()
				if err != nil {
					t.Fatal(err)
				}
				file, err := peer.File()
				peer.Close()
				if err != nil {
					t.Fatal(err)
				}
				// Release our copies even if a later connection fails.
				t.Cleanup(func() { file.Close() })
				cmd.ExtraFiles = append(cmd.ExtraFiles, file)
			}
			stderr, err := cmd.StderrPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if cmd.ProcessState == nil {
					cancel()
					cmd.Wait()
				}
			}()
			for _, file := range cmd.ExtraFiles {
				file.Close()
			}
			trace := bufio.NewReader(stderr)
			if s, err := trace.ReadString('\n'); err != nil || s != "ready\n" {
				t.Fatalf("timer: %q %v", s, err)
			}
			exchangeWorkerTCP(t, clients)
			rest, err := io.ReadAll(trace)
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err != nil || string(rest) != "131072\n" {
				t.Fatalf("completion: %q %v", rest, err)
			}
		})
	}
}

func exchangeWorkerTCP(t *testing.T, clients [8]*net.TCPConn) {
	t.Helper()
	// Let every socket become ready before collecting the replies.
	var requests [len(clients)][]byte
	reply := make([]byte, 1024)
	for round := range 16 {
		for i, c := range clients {
			requests[i] = bytes.Repeat([]byte{byte(i), byte(round)}, len(reply)/2)
			if _, err := c.Write(requests[i]); err != nil {
				t.Fatal(err)
			}
		}
		for i, c := range clients {
			if _, err := io.ReadFull(c, reply); err != nil || !bytes.Equal(reply, requests[i]) {
				t.Fatalf("worker %d round %d: reply mismatch, %v", i, round, err)
			}
		}
	}
	for i, c := range clients {
		if err := c.CloseWrite(); err != nil {
			t.Fatal(err)
		}
		if n, err := c.Read(make([]byte, 1)); n != 0 || err != io.EOF {
			t.Fatalf("worker %d: expected EOF, got %d %v", i, n, err)
		}
	}
}

// The worker creates its own endpoint. Both socket addresses live on
// its stack while the scheduler can run the caller on another thread.
func TestWorkerConnect(t *testing.T) {
	for _, tc := range []struct{ network, ip, family, record, addr string }{
		{"tcp4", "127.0.0.1", "AF_INET", "SockaddrInet4", "[4]byte{127,0,0,1}"},
		{"tcp6", "::1", "AF_INET6", "SockaddrInet6", "[16]byte{15:1}"},
	} {
		t.Run(tc.network, func(t *testing.T) {
			listener, err := net.ListenTCP(tc.network, &net.TCPAddr{IP: net.ParseIP(tc.ip)})
			if err != nil {
				if tc.network == "tcp6" && (errors.Is(err, syscall.EAFNOSUPPORT) || errors.Is(err, syscall.EADDRNOTAVAIL) || errors.Is(err, syscall.EPROTONOSUPPORT)) {
					t.Skipf("no loopback IPv6: %v", err)
				}
				t.Fatal(err)
			}
			defer listener.Close()
			dir := setup(t)
			port := listener.Addr().(*net.TCPAddr).Port
			write(t, dir, "main.go", `package main
import "syscall"
func send(done chan int){
 fd,err:=syscall.Socket(syscall.`+tc.family+`,syscall.SOCK_STREAM,0)
 if err!=nil{done<-1;return}
 var a syscall.`+tc.record+`
 a.Addr=`+tc.addr+`
 if e:=syscall.Bind(fd,&a);e!=nil{done<-2;return}
 a.Port=`+strconv.Itoa(port)+`
 if e:=syscall.Connect(fd,&a);e!=nil{done<-3;return}
 b:=make([]byte,1)
 b[0]=42
 n,e:=syscall.Write(fd,b)
 if e!=nil || n!=1{done<-4;return}
 if x:=syscall.Close(fd);x!=nil{done<-5;return}
 done<-0
}
func main(){
 done:=make(chan int)
 go send(done)
 println(<-done)
}`)
			for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
				defer cancel()
				deadline, _ := ctx.Deadline()
				if err := listener.SetDeadline(deadline); err != nil {
					t.Fatal(err)
				}
				if out, err := testenv.CommandContext(t, ctx, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "0\n" {
					t.Fatalf("%v: %v %q", flags, err, out)
				}
				conn, err := listener.AcceptTCP()
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				if err := conn.SetReadDeadline(deadline); err != nil {
					t.Fatal(err)
				}
				data, err := io.ReadAll(conn)
				if err != nil || !bytes.Equal(data, []byte{42}) {
					t.Fatalf("%v: %v %q", flags, err, data)
				}
			}
		})
	}
}

// Warm four compute helpers, then withhold input from a worker in the
// middle of the inventory. Its M must stay out of the next compute batch.
// The final batch can reuse it after the scheduler collects the read.
func TestWorkerFileBatch(t *testing.T) {
	requireWorkerTrace(t)
	t.Setenv("GOMAXPROCS", "5")
	dir := setup(t)
	const phase = `
 for i:=range 5{go compute(out,i)}
 total=0
 for range 5{v:=<-out;total+=v}
 if total!=5*iterations*(iterations-1)/2+10{return}
`
	write(t, dir, "main.go", `package main
import "syscall"
const iterations=1<<20
func compute(out chan int,i int){
 for j:=range iterations{i+=j}
 println("compute")
 out<-i
}
func read(ready,done chan int){
 p:=make([]byte,1)
 ready<-1
 n,e:=syscall.Read(0,p)
 if e!=nil||n!=1{return}
 done<-int(p[0])
}
func main(){
 out:=make(chan int,5)
 ready:=make(chan int,1)
 done:=make(chan int)
 var total int
`+phase+`
 go read(ready,done)
 <-ready
`+phase+`
 println("ready")
 v:=<-done
 if v!=42{return}
`+phase+`
 println("ok")
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, deny := range []bool{false, true} {
			trace := filepath.Join(t.TempDir(), "events")
			args := []string{"-ff", "-qq", "-o", trace, "-e", "trace=clone,read,write"}
			// After warmup refuse all new threads. A failed compute start
			// must rejoin earlier jobs and retry on the scheduler M.
			if deny {
				args = append(args, "-e", "inject=clone:error=EAGAIN:when=5+")
			}
			args = append(args, filepath.Join(dir, "app"))
			out, tail := inputAfter(t, strings.Repeat("compute\n", 10)+"ready\n", 42, "strace", args...)
			if out != "" || tail != strings.Repeat("compute\n", 5)+"ok\n" {
				t.Fatalf("%v deny=%v: stdout %q stderr %q", flags, deny, out, tail)
			}
			files, err := filepath.Glob(trace + ".*")
			if err != nil {
				t.Fatal(err)
			}
			var reads, starts, failures int
			for _, file := range files {
				data, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				log := string(data)
				starts += strings.Count(log, "clone(")
				failures += strings.Count(log, "EAGAIN")
				if strings.Contains(log, "read(0,") {
					reads++
					before, after, _ := strings.Cut(log, "read(0,")
					if strings.Count(before, "compute") != 1 || strings.Count(after, "compute") != 1 || strings.Contains(log, "clone(") {
						t.Fatalf("expected compute, read, compute on a single helper: %s", log)
					}
				}
			}
			if reads != 1 || starts != 5 || failures != 0 && !deny || failures != 1 && deny {
				t.Fatalf("%v deny=%v: %d readers, %d clone attempts, %d failures", flags, deny, reads, starts, failures)
			}
		}
	}
}

// A child can register more work after its root reaches the join. Keep
// the last leaf blocked in the kernel until it announces the read.
// Neither the returning intermediate task nor a skipped sibling can
// discharge that leaf's obligation.
func TestWorkerFileTreeJoin(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("sync";"sync/atomic";"syscall";"time")
func main(){
 var wg sync.WaitGroup
 var total atomic.Int64
 for i:=range 4{
  wg.Go(func(){
   if i!=2{return}
   wg.Go(func(){
    time.Sleep(time.Millisecond)
    wg.Go(func(){
     buf:=make([]byte,1)
     println("ready")
     n,e:=syscall.Read(0,buf)
     if e==nil&&n==1{total.Add(int64(buf[0]))}
    })
   })
  })
 }
 wg.Wait()
 println(total.Load())
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for range 5 {
			out, tail := inputAfter(t, "ready\n", 42, filepath.Join(dir, "app"))
			if out != "" || tail != "42\n" {
				t.Fatalf("%v: stdout %q stderr %q", flags, out, tail)
			}
		}
	}
}

// The checked process owns both endpoints. Main must let the dialing
// worker run while accept is blocked. Compare ephemeral ports across
// packages and check that successive type assertions alias one object.
func TestWorkerTCPListener(t *testing.T) {
	for _, network := range []string{"tcp4", "tcp6"} {
		t.Run(network, func(t *testing.T) {
			dir := setup(t)
			endpoint := `package endpoint
import "syscall"
func Accept(fd int)(int,syscall.Sockaddr,error){return syscall.Accept4(fd,syscall.SOCK_CLOEXEC)}
func Port(fd int)int{
 a,e:=syscall.Getsockname(fd)
 if e!=nil{return -1}
 if ip,ok:=a.(*syscall.SockaddrInet4);ok{
  if ip.Addr[0]==127 && ip.Addr[3]==1{return ip.Port}
 }
 return -2
}
`
			program := `package main
import ("syscall";"example.org/check/endpoint";"time")
func client(port int,done chan int){
 fd,e:=syscall.Socket(syscall.AF_INET,syscall.SOCK_STREAM,0)
 if e!=nil{done<- -1;return}
 var dst syscall.SockaddrInet4
 dst.Port=port
 dst.Addr=[4]byte{127,0,0,1}
 time.Sleep(time.Millisecond)
 if e:=syscall.Connect(fd,&dst);e!=nil{done<- -2;return}
 port=endpoint.Port(fd)
 p:=make([]byte,17)
 p[0]=42
 n,err:=syscall.Write(fd,p)
 if err!=nil || n!=17{done<- -3;return}
 syscall.Close(fd)
 done<-port
}
func accept(listener int)int{
 defer func(){if recover()!=nil{println("panic")}}()
 fd,peer,err:=endpoint.Accept(listener)
 if err!=nil || peer==nil{return -1}
 p:=make([]byte,17)
 n,e:=syscall.Read(fd,p)
 if e!=nil||n<1||p[0]!=42{return -2}
 other,f:=syscall.Getpeername(fd)
 syscall.Close(fd)
 if f!=nil{return -3}
 port:=0
 if x,ok:=peer.(*syscall.SockaddrInet4);ok{
  port=x.Port
  x.Port=123
 }
 if x,ok:=peer.(*syscall.SockaddrInet4);ok{
  if x.Port!=123{return -4}
 }
 if a,ok:=other.(*syscall.SockaddrInet4);ok{
  if a.Port==port && a.Addr[0]==127{return port}
 }
 return -5
}
func main(){
 fd,e:=syscall.Socket(syscall.AF_INET,syscall.SOCK_STREAM,0)
 if e!=nil{return}
 var addr syscall.SockaddrInet4
 addr.Addr=[4]byte{127,0,0,1}
 if e:=syscall.Bind(fd,&addr);e!=nil{return}
 var timeout syscall.Timeval
 timeout.Sec=10
 if e:=syscall.SetsockoptTimeval(fd,syscall.SOL_SOCKET,syscall.SO_RCVTIMEO,&timeout);e!=nil{return}
 if e:=syscall.Listen(fd,8);e!=nil{return}
 port:=endpoint.Port(fd)
 if port<1{return}
 done:=make(chan int)
 go client(port,done)
 remote:=accept(fd)
 local:= <-done
 syscall.Close(fd)
 println(local>0,local==remote)
}
`
			if network == "tcp6" {
				probe, err := net.ListenTCP("tcp6", &net.TCPAddr{IP: net.IPv6loopback})
				if err != nil {
					if errors.Is(err, syscall.EAFNOSUPPORT) || errors.Is(err, syscall.EADDRNOTAVAIL) || errors.Is(err, syscall.EPROTONOSUPPORT) {
						t.Skipf("no loopback IPv6: %v", err)
					}
					t.Fatal(err)
				}
				probe.Close()
				v6 := strings.NewReplacer("AF_INET", "AF_INET6", "SockaddrInet4", "SockaddrInet6", "[4]byte{127,0,0,1}", "[16]byte{15:1}", "ip.Addr[0]==127 && ip.Addr[3]==1", "ip.Addr[15]==1 && ip.ZoneId==0", "a.Addr[0]==127", "a.Addr[15]==1")
				endpoint, program = v6.Replace(endpoint), v6.Replace(program)
			}
			write(t, dir, "endpoint/endpoint.go", endpoint)
			write(t, dir, "main.go", program)
			checkProfiles(t, dir, "true true\n")
		})
	}
}

// Supply a real accepted descriptor but model a family unknown to Go.
// The low byte is still AF_INET, so checking only it would leak the
// descriptor and publish the wrong concrete type. The lowest available
// descriptor must be available again after conversion fails.
func TestWorkerTCPUnknownFamily(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func main(){
 defer func(){if recover()!=nil{println("panic")}}()
 next,e:=syscall.Dup(3)
 if e!=nil{return}
 syscall.Close(next)
 fd,a,err:=syscall.Accept(3)
 check,f:=syscall.Dup(3)
 println(fd,a==nil,err==syscall.EAFNOSUPPORT,check==next,f==nil)
 syscall.Close(check)
 syscall.Close(3)
}`)
	const call = "n := ownershipSysAccept4(fd, &addr, &size, flags)"
	overlay := packageSourceOverlay(t, "runtime", "ownership_socket_linux_amd64.go", [2]string{call, call + "\n\taddr[1] = 1"})
	if out, err := build(t, dir, "-ownership", overlay); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	file, err := listener.File()
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	peer, err := net.DialTCP("tcp4", nil, listener.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	cmd := testenv.Command(t, filepath.Join(dir, "app"))
	cmd.ExtraFiles = []*os.File{file}
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "0 true true true true\n" {
		t.Fatalf("%v: %q", err, out)
	}
}

// The extra parked worker makes the initial read require an M. Wait
// until the scheduler offers the P before releasing the input. No
// worker or timer is ready during the consecutive writes. The writer
// must be able to keep its M, then return a newly installed timer to
// the scheduler before sending the owned buffer.
func TestWorkerFileContinuation(t *testing.T) {
	requireWorkerTrace(t)
	const source = `package main
import("syscall";"time")
func park(stop chan int){%s<-stop}
func read(done chan []byte){
 p:=make([]byte,1)
 n,e:=syscall.Read(0,p)
 if e!=nil||n!=1{return}
 var tv syscall.Timeval
 for range 32{
  k,err:=syscall.Select(0,nil,nil,nil,&tv)
  if err!=nil||k!=0{return}
  m,w:=syscall.Write(1,p)
  if m!=1||w!=nil{return}
 }
 time.Sleep(1)
 done<-p
}
func main(){
 done:=make(chan []byte)
 stop:=make(chan int)
 go read(done)
 go park(stop)
 p:= <-done
 if len(p)==1{println(p[0])}
}`
	for _, tc := range []struct{ name, delay string }{
		{"idle", ""},
		{"timer", "time.Sleep(time.Minute);"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(source, tc.delay))
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				traceFileContinuation(t, filepath.Join(dir, "app"), tc.delay != "", false)
			}
		})
	}
}

// Two blocked readers let the scheduler offer more than one P.
// Only stdin becomes ready. In each dispatch 63 loop polls fit
// before the next write. The 64th must hand control back even if
// the scheduler has not recalled the offer. Neither the bound nor
// the step is known at the loop declaration.
func TestWorkerFilePollInterval(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	write(t, dir, "main.go", `package main

import (
	"syscall"
	"time"
)

func wait() {
	p := make([]byte, 1)
	_, _ = syscall.Read(3, p)
}
func advance(n, step int) int {
	for n > 0 {
		n -= step
	}
	return n
}
func relay(done chan int) {
	p := make([]byte, 1)
	n, e := syscall.Read(0, p)
	if e != nil || n != 1 {
		return
	}
	for range 32 {
		if advance(63, 1) != 0 {
			return
		}
		m, err := syscall.Write(1, p)
		if m != 1 || err != nil {
			return
		}
	}
	if advance(64, 1) != 0 {
		return
	}
	m, err := syscall.Write(1, p)
	if m != 1 || err != nil {
		return
	}
	done <- int(p[0])
}
func main() {
	done := make(chan int)
	go wait()
	go relay(done)
	select {
	case v := <-done:
		println(v)
	case <-time.After(time.Minute):
		println("timeout")
	}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, procs := range []string{"1", "4"} {
			t.Setenv("GOMAXPROCS", procs)
			traceFileContinuation(t, filepath.Join(dir, "app"), true, true)
		}
	}
}

func traceFileContinuation(t *testing.T, app string, timed, poll bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	prefix := filepath.Join(t.TempDir(), "io")
	cmd := testenv.CommandContext(t, ctx, "strace", "-qq", "-ff", "-e", "trace=futex,read,write,select", "-o", prefix, app)
	writes, probes := 32, 32
	if poll {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		defer w.Close()
		cmd.ExtraFiles = []*os.File{r}
		writes, probes = 33, 0
	}
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	var out, log bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// strace -ff flushes a syscall's arguments on entry. The low
	// word of ownershipFileDone is 1 on an offer with no borrowers.
	wait := "FUTEX_WAIT_PRIVATE, 1, NULL"
	if timed {
		wait = "FUTEX_WAIT_BITSET_PRIVATE, 1, {tv_sec="
	}
	var reader string
	offered := false
	blocked := !poll
	for ctx.Err() == nil && (!offered || reader == "" || !blocked) {
		paths, _ := filepath.Glob(prefix + ".*")
		for _, path := range paths {
			data, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			if bytes.Contains(data, []byte(wait)) {
				offered = true
			}
			if bytes.Contains(data, []byte("read(3,")) {
				blocked = true
			}
			if bytes.Contains(data, []byte("read(0,")) {
				reader = path
			}
		}
		if !offered || reader == "" || !blocked {
			time.Sleep(time.Millisecond)
		}
	}
	_, writeErr := io.WriteString(input, "*")
	input.Close()
	if err := cmd.Wait(); err != nil || writeErr != nil || out.String() != strings.Repeat("*", writes) || log.String() != "42\n" {
		t.Fatalf("offer=%v reader=%q input=%v exit=%v stdout=%q stderr=%q", offered, reader, writeErr, err, out.String(), log.String())
	}
	data, err := os.ReadFile(reader)
	if err != nil {
		t.Fatal(err)
	}
	// With no competing work the same M can borrow again until
	// a new timer or an exhausted poll interval forces a handoff.
	_, afterRead, _ := bytes.Cut(data, []byte("read(0,"))
	before, _, found := bytes.Cut(afterRead, []byte("futex("))
	if !found || bytes.Count(before, []byte("write(1,")) != 32 || bytes.Count(before, []byte("select(0,")) != probes {
		t.Fatalf("unexpected handoff in read/write sequence:\n%s", data)
	}
}

// The reader won't drain the pipe until the deadline wins. The writer
// has to release the P before every syscall, including a call that
// blocks after the worker has already borrowed the P many times.
func TestWorkerFileDeadline(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("syscall"; "time")
func write(done chan int) {
 p:=make([]byte,4096)
 for range 512 {
  n,e:=syscall.Write(1,p)
  if e!=nil||n!=len(p){done<-0;return}
 }
 done<-1
}
func main(){
 done:=make(chan int)
 go write(done)
 select {
 case <-done: println("early");return
 case <-time.After(10*time.Millisecond): println("drain")
 }
 println(<-done)
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		cmd := testenv.CommandContext(t, ctx, filepath.Join(dir, "app"))
		out, err := cmd.StdoutPipe()
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		log, err := cmd.StderrPipe()
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			cancel()
			t.Fatal(err)
		}
		lines := bufio.NewReader(log)
		first, firstErr := lines.ReadString('\n')
		n, readErr := io.Copy(io.Discard, out)
		last, lastErr := io.ReadAll(lines)
		waitErr := cmd.Wait()
		cancel()
		if firstErr != nil || readErr != nil || lastErr != nil || waitErr != nil ||
			first != "drain\n" || string(last) != "1\n" || n != 512*4096 {
			t.Fatalf("%v: stderr %q %q, wrote %d bytes, errors %v %v %v %v", flags, first, last, n, firstErr, readErr, lastErr, waitErr)
		}
	}
}

// Closing stdin releases more readers than there are inline slots.
// A worker can return at another syscall, a timer or a channel retry.
// Check transfer of each buffer after a second descriptor operation.
func TestWorkerFileReturns(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("syscall";"time")
const count=12
func worker(ready chan int, done chan []byte, id int) {
 p:=make([]byte,2)
 p[1]=byte(id)
 ready<-1
 n,err:=syscall.Read(0,p[:1])
 if err!=nil||n<0||n>1{return}
 if id%3!=0 {
  var tv syscall.Timeval
  for range 8 {
   k,w:=syscall.Select(0,nil,nil,nil,&tv)
   if w==syscall.EINTR{continue}
   if w!=nil||k!=0{return}
  }
 }
 if id%2==0 {
  m,e:=syscall.Write(1,p[1:])
  if e!=nil||m!=1{return}
 }
 if id%3==0 {time.Sleep(1)}
 done<-p
}
func main(){
 ready:=make(chan int,count)
 done:=make(chan []byte)
 for i:=range count {go worker(ready,done,i)}
 for range count {<-ready}
 println("ready")
 var total,mask int
 for range count {
  p:=<-done
  if len(p)!=2{return}
  total+=int(p[0])
  mask|=1<<p[1]
 }
 println(total,mask)
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, procs := range []string{"1", "2", "4", "8"} {
			t.Setenv("GOMAXPROCS", procs)
			out, tail := inputAfter(t, "ready\n", 42, filepath.Join(dir, "app"))
			ids := []byte(out)
			slices.Sort(ids)
			if string(ids) != "\x00\x02\x04\x06\x08\x0a" || tail != "42 4095\n" {
				t.Fatalf("%v GOMAXPROCS=%s: stdout %q stderr %q", flags, procs, out, tail)
			}
		}
	}
}

// Keep several handlers busy across listener shutdown. Only release
// their final input after the kernel has stopped admitting connections.
func TestWorkerTCPDrain(t *testing.T) {
	for _, mode := range []string{"tcppool", "tcpbuffered", "tcplines,tcpsnapshots", "tcpwatch,tcpbuffered", "tcpcollect", "tcpcollect,tcpsnapshots", "tcprecords,tcpsnapshots", "tcptext,tcpsnapshots", "tcplatin1,tcpsnapshots", "tcpjson,tcpsnapshots", "tcpjson,tcpbuffered,tcpsnapshots", "tcpjson,tcpdurations,tcpbuffered,tcpsnapshots", "tcpjson,tcpalarms,tcpbuffered,tcpsnapshots", "tcppaths,tcpsnapshots", "tcpnormalize,tcpsnapshots", "tcpvectors,tcpsnapshots", "tcptelemetry,tcpsnapshots", "tcpendpoints,tcpsnapshots"} {
		t.Run(mode, func(t *testing.T) { testWorkerTCPMode(t, mode) })
	}
}

func testWorkerTCPMode(t *testing.T, mode string) {
	for _, profile := range []struct {
		name  string
		flags []string
	}{
		{"ordinary", nil},
		{"ownership", []string{"-ownership"}},
		{"debug", []string{"-ownership", "-gcflags=all=-N -l"}},
	} {
		t.Run(profile.name, func(t *testing.T) {
			app := filepath.Join(t.TempDir(), "server")
			args := []string{"build", "-buildvcs=false", "-tags=tcphandlers," + mode, "-o", app}
			cmd := testenv.Command(t, testenv.GoToolPath(t), append(args, profile.flags...)...)
			cmd.Dir = filepath.Join("testdata", "tcpbench")
			cmd.Env = append(cmd.Environ(), "GOFLAGS=", "CGO_ENABLED=0", "GOWORK=off")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("build: %v\n%s", err, out)
			}
			for _, procs := range []int{1, 4} {
				t.Run(fmt.Sprint(procs), func(t *testing.T) { testWorkerTCPDrain(t, app, procs, mode) })
			}
		})
	}
}

func testWorkerTCPDrain(t *testing.T, app string, procs int, mode string) {
	interactive := strings.HasPrefix(mode, "tcplines")
	latin1 := strings.HasPrefix(mode, "tcplatin1")
	receipts := strings.HasPrefix(mode, "tcpjson")
	durations := strings.Contains(mode, "tcpdurations")
	alarms := strings.Contains(mode, "tcpalarms")
	paths := strings.HasPrefix(mode, "tcppaths")
	normalize := strings.HasPrefix(mode, "tcpnormalize")
	vectors := strings.HasPrefix(mode, "tcpvectors")
	telemetry := strings.HasPrefix(mode, "tcptelemetry")
	endpoints := strings.HasPrefix(mode, "tcpendpoints")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := testenv.CommandContext(t, ctx, app)
	cmd.Env = append(cmd.Environ(), "GOMAXPROCS="+strconv.Itoa(procs))
	stop, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cancel()
			cmd.Wait()
		}
	}()
	r := bufio.NewReader(output)
	line, err := r.ReadString('\n')
	if err != nil {
		t.Fatalf("server startup: %q, %v", line, err)
	}
	addr := net.JoinHostPort("127.0.0.1", strings.TrimSpace(line))
	dial := func() (net.Conn, error) { return new(net.Dialer).DialContext(ctx, "tcp4", addr) }
	if strings.HasPrefix(mode, "tcpwatch") {
		count := testWatchRequests(t, dial, stop)
		total, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Wait(); err != nil || string(total) != fmt.Sprintln(count) {
			t.Fatalf("server drain: %q, %v", total, err)
		}
		return
	}
	var clients []net.Conn
	const size = 8194
	// Terminate the first record so even a line-buffered handler can
	// acknowledge it before shutdown. Leave the final record unterminated.
	record := func(i int) []byte {
		b := bytes.Repeat([]byte{byte(i)}, size)
		if latin1 {
			for j := range b {
				b[j] = byte(0xe0 + i)
			}
		}
		if endpoints {
			for j := range b {
				b[j] = byte('a' + i)
			}
			b[0] = '['
			copy(b[size-5:], "]:80")
		}
		if telemetry {
			for j := 0; j+16 <= len(b); j += 16 {
				binary.BigEndian.PutUint32(b[j:], math.MaxUint32)
				binary.BigEndian.PutUint32(b[j+4:], uint32(3*i))
				binary.BigEndian.PutUint32(b[j+8:], uint32(i+1))
				binary.BigEndian.PutUint32(b[j+12:], 1)
			}
			return b
		}
		if vectors {
			// Leave two bytes of an incomplete frame buffered across
			// shutdown. The final byte must not trigger a response.
			for j := 0; j+16 <= len(b); j += 16 {
				binary.BigEndian.PutUint64(b[j:], math.Float64bits(float64(3*(i+1))))
				binary.BigEndian.PutUint64(b[j+8:], math.Float64bits(float64(-4*(i+1))))
			}
			return b
		}
		if durations || alarms {
			// A long run of leading zeros crosses buffer boundaries.
			// Alternate valid and unknown units without changing length.
			b = bytes.Repeat([]byte{'0'}, size)
			b[size-4] = '1' + byte(i)
			copy(b[size-3:], "ms\n")
			if i%2 != 0 {
				b[size-2] = 'x'
			}
			return b
		}
		if receipts {
			// Alternate complete strings and strings missing the opening quote.
			for j := range b {
				b[j] = byte('a' + i)
			}
			if i%2 == 0 {
				b[0] = '"'
			}
			b[size-2] = '"'
		}
		if normalize {
			for j := range b {
				b[j] = byte('a' + i)
			}
			copy(b, "/api/../v1//")
		}
		if paths {
			b[0], b[64+i], b[size-5] = '/', '/', '.'
		}
		b[size-1] = '\n'
		return b
	}
	reply := func(i int) []byte {
		if latin1 {
			return fmt.Appendf(nil, "%q\n", strings.Repeat(string(rune(0xe0+i)), size-1))
		}
		if endpoints {
			return fmt.Appendf(nil, "%q\n", strings.Repeat(string(rune('a'+i)), size-6)+":80")
		}
		if telemetry {
			row := fmt.Appendf(nil, `{"bytes":%d,"requests":%d}`+"\n", uint64(math.MaxUint32)+uint64(i+1), 3*i+1)
			return bytes.Repeat(row, size/16)
		}
		if vectors {
			row := fmt.Appendf(nil, "{\"magnitude\":%d,\"valid\":true}\n", 5*(i+1))
			return bytes.Repeat(row, size/16)
		}
		if normalize {
			return fmt.Appendf(nil, "%q\n", "/v1/"+strings.Repeat(string(rune('a'+i)), size-1-len("/api/../v1//")))
		}
		if paths {
			return fmt.Appendf(nil, "{\"file\":%d,\"ext\":%d,\"absolute\":true}\n", 65+i, size-5)
		}
		if durations || alarms {
			d, err := time.ParseDuration(string(record(i)[:size-1]))
			if alarms {
				return fmt.Appendf(nil, "{\"delay\":%d,\"fired\":%t}\n", d, err == nil)
			}
			return fmt.Appendf(nil, "{\"timeout\":%d,\"valid\":%t}\n", d, err == nil)
		}
		if receipts {
			return fmt.Appendf(nil, "{\"bytes\":%d,\"valid\":%t}\n", size, i%2 == 0)
		}
		return record(i)
	}
	last := byte(42)
	final := []byte{last}
	if latin1 {
		last = 0xff
		final = []byte("\"ÿ\"\n")
	}
	if endpoints {
		final = []byte("\"\"\n")
	}
	if vectors || telemetry {
		final = nil
	}
	if normalize {
		final = []byte("\"*\"\n")
	}
	if paths {
		final = []byte("{\"file\":0,\"ext\":1,\"absolute\":false}\n")
	}
	if alarms {
		last = '0'
		final = []byte("{\"delay\":0,\"fired\":true}\n")
	} else if durations {
		last = '0'
		final = []byte("{\"timeout\":0,\"valid\":true}\n")
	} else if receipts {
		last = '7'
		final = []byte("{\"bytes\":1,\"valid\":true}\n")
	}
	transferred := 0
	for i := range 8 {
		c, err := dial()
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		deadline, _ := ctx.Deadline()
		if err := c.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		if interactive {
			// Each reply must be complete before the next request. Cross
			// both buffer boundaries without closing the write side.
			for _, n := range []int{1, 31, 32, 33, 63, 64, 65} {
				request := append(bytes.Repeat([]byte{byte(i)}, n-1), '\n')
				if _, err := c.Write(request); err != nil {
					t.Fatal(err)
				}
				got := make([]byte, n)
				if _, err := io.ReadFull(c, got); err != nil || !bytes.Equal(request, got) {
					t.Fatalf("handler %d, %d-byte request: %x, %v", i, n, got, err)
				}
				transferred += n
			}
		}
		if _, err := c.Write(record(i)); err != nil {
			t.Fatal(err)
		}
		// A response proves the connection left the listen backlog.
		var first [1]byte
		if _, err := io.ReadFull(c, first[:]); err != nil || first[0] != reply(i)[0] {
			t.Fatalf("handler %d: %x, %v", i, first, err)
		}
		clients = append(clients, c)
	}
	// More than one copy buffer must be consumed before EOF cancels
	// the listener. The handlers above still own their connections.
	if _, err := stop.Write(bytes.Repeat([]byte("drain"), 4096)); err != nil {
		t.Fatal(err)
	}
	if err := stop.Close(); err != nil {
		t.Fatal(err)
	}
	for {
		c, err := dial()
		if errors.Is(err, syscall.ECONNREFUSED) {
			break
		}
		// Shutdown can reset a handshake already in the backlog.
		// Probe again until the listener refuses a new connection.
		if err == nil {
			c.Close()
		} else if !errors.Is(err, syscall.ECONNRESET) {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	for i, c := range clients {
		if _, err := c.Write([]byte{last}); err != nil {
			t.Fatal(err)
		}
		if err := c.(*net.TCPConn).CloseWrite(); err != nil {
			t.Fatal(err)
		}
		want := append(reply(i)[1:], final...)
		got, err := io.ReadAll(io.LimitReader(c, int64(len(want)+1)))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("handler %d: %d bytes, %v", i, len(got), err)
		}
	}
	total, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil || string(total) != fmt.Sprintln(len(clients)*(size+1)+transferred) {
		t.Fatalf("server drain: %q, %v", total, err)
	}
}

// Start cancellation only after all workers have acknowledged a long
// poll. No sleep is needed to order publication or shutdown with reads.
func testWatchRequests(t *testing.T, dial func() (net.Conn, error), stop io.Closer) int {
	t.Helper()
	var clients [8]net.Conn
	var replies [len(clients)]*json.Decoder
	for i := range clients {
		conn, err := dial()
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := conn.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
			t.Fatal(err)
		}
		clients[i] = conn
		replies[i] = json.NewDecoder(conn)
	}
	send := func(i int, s string) {
		t.Helper()
		if _, err := io.WriteString(clients[i], s); err != nil {
			t.Fatal(err)
		}
	}
	limit := 24 * time.Hour
	var waiting [len(clients)]time.Duration
	var completed [len(clients)]int
	want := func(i int, key string) {
		t.Helper()
		var v struct {
			Sequence                                     int
			Waiting, Changed, Expired, Canceled, Invalid bool
			Limit                                        int64
		}
		if err := replies[i].Decode(&v); err != nil {
			t.Fatalf("client %d waiting for %s: %v", i, key, err)
		}
		if key == "waiting" {
			waiting[i] = limit
		}
		if time.Duration(v.Limit) != waiting[i] {
			t.Fatalf("client %d: limit %v, want %v", i, time.Duration(v.Limit), waiting[i])
		}
		if !v.Waiting {
			waiting[i] = 0
		}
		if v.Sequence != completed[i]+1 {
			t.Fatalf("client %d: reply %d, want %d", i, v.Sequence, completed[i]+1)
		}
		for k, value := range map[string]bool{"waiting": v.Waiting, "changed": v.Changed, "expired": v.Expired, "canceled": v.Canceled, "invalid": v.Invalid} {
			if value != (k == key) {
				t.Fatalf("client %d: got %+v, want %s", i, v, key)
			}
		}
		if !v.Waiting {
			completed[i]++
		}
	}
	send(0, strings.Repeat("x", 257)+"\n0s\n1h\n")
	want(0, "invalid")
	want(0, "waiting")
	want(0, "expired")
	want(0, "waiting")
	// The active waiter keeps the policy it acknowledged. Apply a
	// lower limit from another connection and verify it immediately.
	send(1, "limit 2h\n3h\n")
	want(1, "changed")
	limit = 2 * time.Hour
	want(1, "invalid")
	// The first waiter retained blue. Switching topics must not
	// redirect it, even if the green publication comes first.
	send(1, "green\n")
	want(1, "changed")
	send(2, "1h\n")
	want(2, "waiting")
	send(1, "publish\n")
	want(1, "changed")
	want(2, "changed")
	send(1, "blue\npublish\n")
	want(1, "changed")
	want(1, "changed")
	want(0, "changed")
	// Leave a message queued on blue. Green must have its own
	// buffer and neither switch may discard either message.
	send(1, "publish\npublish\ngreen\npublish\n")
	want(1, "changed")
	want(1, "invalid")
	want(1, "changed")
	want(1, "changed")
	send(2, "1h\nblue\n1h\n")
	want(2, "waiting")
	want(2, "changed")
	want(2, "changed")
	want(2, "waiting")
	want(2, "changed")
	send(1, "1ms\n")
	want(1, "waiting")
	want(1, "expired")
	// Reload from each connection in turn. Cancellation must report
	// eight distinct policies, regardless of the order of wakeups.
	for i := range clients {
		limit = time.Duration(i+3) * time.Hour
		send(i, "limit "+limit.String()+"\n1h\n")
		want(i, "changed")
		want(i, "waiting")
	}
	if err := stop.Close(); err != nil {
		t.Fatal(err)
	}
	for i := range clients {
		want(i, "canceled")
		if err := replies[i].Decode(new(any)); err != io.EOF {
			t.Fatalf("client %d after shutdown: %v", i, err)
		}
	}
	return 2*len(clients) + 18
}

// A zero-time probe returns through the scheduler queue even when a
// helper is available. Each completed probe starts a new interval.
// The 64th poll yields and publishing a peer ends the next interval.
func TestQueuedFilePollInterval(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"

func advance(n, step int) {
	for n > 0 { n -= step }
}
func work(done chan int) {
	var tv syscall.Timeval
	for range 3 {
		n, err := syscall.Select(0, nil, nil, nil, &tv)
		if n != 0 || err != nil { return }
		advance(32, 1)
		advance(31, 1)
	}
	advance(1, 1)
	done <- 1
	advance(1, 1)
	done <- 2
}
func main() {
	done := make(chan int)
	go work(done)
	a := <-done
	b := <-done
	println(a, b)
}`)
	const marker = "own.state = ownershipYielding"
	overlay := runtimeSourceOverlay(t, "ownership_parallel_linux_amd64.go", [2]string{marker, `ownershipWrite("y");` + marker})
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil || string(out) != "yy1 2\n" {
			t.Fatalf("%v: %v %q", flags, err, out)
		}
	}
}

// Publish the deadline while more readers than inline helper slots
// hold private buffers in the kernel. Half-close only after the timer
// has withdrawn the losing receive, then collect every buffer once.
func TestWorkerFileDeadlineDrain(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import (
	"syscall"
	"time"
)

const readers = 12

func read(fd, id int, ready chan int, done chan []byte) {
	p := make([]byte, 65537)
	p[1] = byte(id)
	ready <- 1
	for {
		n, err := syscall.Read(fd, p[:1])
		if err == syscall.EINTR { continue }
		if n != 0 || err != nil { p[0] = 1 }
		break
	}
	done <- p
}

func main() {
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil { return }
	defer syscall.Close(pair[0])
	defer syscall.Close(pair[1])
	ready := make(chan int, readers)
	done := make(chan []byte)
	for i := range readers { go read(pair[0], i, ready, done) }
	for range readers { <-ready }
	start := time.Now()
	const delay = 10 * time.Millisecond
	select {
	case <-done:
		println("premature read")
		return
	case <-time.After(delay):
		if time.Since(start) < delay { println("premature deadline") }
	}
	if syscall.Shutdown(pair[1], syscall.SHUT_WR) != nil { return }
	mask := 0
	for range readers {
		p := <-done
		if len(p) != 65537 || p[0] != 0 { return }
		mask |= 1 << p[1]
	}
	println(mask)
}`)
	for _, procs := range []string{"1", "4"} {
		t.Run(procs, func(t *testing.T) {
			t.Setenv("GOMAXPROCS", procs)
			checkProfiles(t, dir, "4095\n")
		})
	}
}
