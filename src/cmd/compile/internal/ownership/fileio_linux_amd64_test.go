// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"context"
	"internal/testenv"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Check the data stream separately from diagnostics. A successful
// write to stderr could otherwise conceal a write to the wrong fd.
func TestFileBuffers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "relay/relay.go", `package relay
import "syscall"
func Get(fd int,b []byte)(int,error){return syscall.Read(fd,b)}
func Put(fd int,b []byte)(int,error){return syscall.Write(fd,b)}
`)
	write(t, dir, "main.go", `package main
import("example.org/check/relay";"syscall")
func main(){
 p:=make([]byte,8)
 p[7]='!'
 a,e:=relay.Get(syscall.Stdin,p[:0])
 if a!=0||e!=nil{return}
 n,r:=relay.Get(syscall.Stdin,p)
 if r!=nil||n!=5||p[0]!='x'||p[4]!=255||p[7]!='!'{return}
 k,w:=relay.Put(syscall.Stdout,p)
 if w!=nil||k!=8{return}
 b,f:=relay.Get(syscall.Stdin,p)
 if b!=0||f!=nil||p[7]!='!'{return}
 println("ok")
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		cmd := testenv.Command(t, filepath.Join(dir, "app"))
		cmd.Stdin = bytes.NewReader([]byte{'x', 0, 1, 2, 255})
		var buf bytes.Buffer
		cmd.Stderr = &buf
		out, err := cmd.Output()
		if err != nil || !bytes.Equal(out, []byte{'x', 0, 1, 2, 255, 0, 0, '!'}) || buf.String() != "ok\n" {
			t.Fatalf("%v: %v stdout %q stderr %q", flags, err, out, buf.String())
		}
	}
}

func TestFileError(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func main(){
 p:=make([]byte,1)
 p[0]=42
 n,e:=syscall.Read(-1,p)
 if n==-1&&e!=nil {println(e.Error())}
 m,w:=syscall.Write(-1,p[:0])
 if m==-1&&w!=nil&&p[0]==42 {println(w.Error())}
}`)
	checkProfiles(t, dir, "bad file descriptor\nbad file descriptor\n")
}

func TestFileErrorIdentity(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("syscall";"errors")
var same=errors.New("bad file descriptor")
func main(){
 p:=make([]byte,2)
 n,e:=syscall.Read(-1,p)
 if n==-1&&e==syscall.EBADF&&syscall.EINTR!=e&&e!=same&&errors.Is(e,syscall.EBADF){println(e.Error())}
}`)
	checkProfiles(t, dir, "bad file descriptor\n")
}

func TestScalarStringMethod(t *testing.T) {
	dir := setup(t)
	write(t, dir, "code/code.go", `package code
type Code int
func(c Code)String()string{
 if c==0{return "none"}
 p:=make([]byte,1)
 p[0]=byte(c)
 return string(p)
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/code"
func main(){
 a:=code.Code(0).String()
 b:=code.Code('X').String()
 println(a)
 println(b)
}`)
	checkProfiles(t, dir, "none\nX\n")
}

// A returned constant and a kernel result must compare equal across
// packages and retain the same target-specific error text.
func TestImportedErrno(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/err.go", `package leaf
import "syscall"
func Error(known bool) error {
	if known {return syscall.EBADF}
	return syscall.Errno(4095)
}`)
	write(t, dir, "main.go", `package main
import ("syscall";"example.org/check/leaf")
func main() {
	e:=leaf.Error(true)
	_,err:=syscall.Read(-1,nil)
	if e!=nil && err!=nil && e==syscall.EBADF && err==syscall.EBADF {println(e.Error(),err.Error())}
	f:=leaf.Error(false)
	if f!=nil && f==syscall.Errno(4095) {println(f.Error())}
}`)
	checkProfiles(t, dir, "bad file descriptor bad file descriptor\nerrno 4095\n")
}

func TestErrnoMethod(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func show(n uintptr){s:=syscall.Errno(n).Error();println(s)}
func main(){show(0);show(1);show(41);show(133);show(4095);show(4096);show(^uintptr(0))}`)
	var want string
	for _, n := range []uintptr{0, 1, 41, 133, 4095, 4096, ^uintptr(0)} {
		want += syscall.Errno(n).Error() + "\n"
	}
	checkProfiles(t, dir, want)
}

func TestFileNonblocking(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func main(){
 p:=make([]byte,1)
 n,e:=syscall.Read(3,p)
 if n==-1&&e==syscall.EAGAIN&&e==syscall.EWOULDBLOCK{println("ok")}
}`)
	// Preserve nonblocking mode across the Fd calls in StartProcess.
	var pair [2]int
	if err := syscall.Pipe2(pair[:], syscall.O_NONBLOCK|syscall.O_CLOEXEC); err != nil {
		t.Fatal(err)
	}
	r := os.NewFile(uintptr(pair[0]), "reader")
	defer r.Close()
	defer syscall.Close(pair[1])
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		cmd := testenv.CommandContext(t, ctx, filepath.Join(dir, "app"))
		cmd.ExtraFiles = []*os.File{r}
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != "ok\n" {
			t.Fatalf("%v: %v %q", flags, err, out)
		}
	}
}

func TestFileReject(t *testing.T) {
	for _, tc := range []struct{ name, want, body string }{
		{"read alias", "overlapping exclusive borrows", `func main(){p:=make([]byte,4);f(p,p)}
func f(p,q []byte){n,e:=syscall.Read(0,p);if len(q)>0{println(n,e==nil,q[0])}}`},
		{"worker read alias", "overlapping exclusive borrows", `func main(){c:=make(chan int);go work(c);println(<-c)}
func work(c chan int){p:=make([]byte,4);f(p,p);c<-0}
func f(p,q []byte){n,e:=syscall.Read(0,p);if len(q)>0{println(n,e==nil,q[0])}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"syscall\"\n"+tc.body)
			rejectProfilesWith(t, dir, tc.want)
		})
	}
}

// syscall.Write exposes EPIPE. The higher level os.File.Write has a
// separate policy for stdout and stderr. Check both a standard descriptor
// and one passed through ExtraFiles.
func TestFileBrokenPipe(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func send(fd int){
 p:=make([]byte,16)
 n,e:=syscall.Write(fd,p)
 if n==-1&&e==syscall.EPIPE{println(e.Error())}
}
func main(){send(3);send(1)}
`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		r.Close()
		cmd := testenv.Command(t, filepath.Join(dir, "app"))
		cmd.Stdout = w
		cmd.ExtraFiles = []*os.File{w}
		var buf bytes.Buffer
		cmd.Stderr = &buf
		err = cmd.Run()
		w.Close()
		if err != nil || buf.String() != "broken pipe\nbroken pipe\n" {
			t.Fatalf("%v: %v %q", flags, err, buf.String())
		}
	}
}

// Both methods normalize negative results. io.Copy must see the
// sentinel at EOF, and must never pass bytes beyond the read prefix
// to Write. Check reclamation at each exit, even after a short read.
func TestFileCopy(t *testing.T) {
	dir := setup(t)
	write(t, dir, "stream/stream.go", `package stream
import ("io";"syscall")
type FD int
func(f FD)Read(p []byte)(int,error){
 n,err:=syscall.Read(int(f),p)
 if err!=nil{return 0,err}
 if n==0&&len(p)>0{return 0,io.EOF}
 return n,nil
}
func(f FD)Write(p []byte)(int,error){
 n,err:=syscall.Write(int(f),p)
 if n<0{return 0,err}
 return n,err
}`)
	write(t, dir, "main.go", `package main
import("example.org/check/stream";"io";"syscall")
func transfer(dst,src int)(int64,error){
 b:=make([]byte,65537)
 return io.CopyBuffer(stream.FD(dst),stream.FD(src),b)
}
func main(){
 a,r:=transfer(1,-1)
 if a!=0||r!=syscall.EBADF{return}
 n,e:=transfer(1,0)
 if e!=nil||n!=1048577{return}
 m,w:=transfer(-1,3)
 if m!=0||w!=syscall.EBADF{return}
 k,err:=io.Copy(stream.FD(1),stream.FD(0))
 if k==0&&err==nil{println("ok")}
}`)
	data := make([]byte, 1048577)
	for i := range data {
		data[i] = byte(i ^ (i >> 9))
	}
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{nil, {"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		func() {
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			_, err = w.Write([]byte{42})
			w.Close()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			cmd := testenv.CommandContext(t, ctx, filepath.Join(dir, "app"))
			cmd.Stdin = bytes.NewReader(data)
			cmd.ExtraFiles = []*os.File{r}
			var log bytes.Buffer
			cmd.Stderr = &log
			out, err := cmd.Output()
			if err != nil || !bytes.Equal(out, data) {
				t.Fatalf("%v: %v copied %d bytes, stderr %q", flags, err, len(out), log.Bytes())
			}
			if flags == nil {
				if log.String() != "ok\n" {
					t.Fatalf("ordinary stderr %q", log.Bytes())
				}
				return
			}
			stats, err := readLedger(&log, "ok\n", func(g generation, _ uint64) {
				if g.size != 65537 {
					t.Errorf("unexpected allocation %+v", g)
				}
			})
			if err != nil || stats.acquired != 3 || stats.peakObjects != 1 || stats.peakBytes != 65537 {
				t.Fatalf("%v: %+v %v", flags, stats, err)
			}
		}()
	}
}

func TestFileCountReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"raw", "n,e:=syscall.Read(-1,p);return n,e"},
		{"wrong error", "n,e:=syscall.Read(-1,p);_,w:=syscall.Write(1,p);if w!=nil{return 0,w};return n,e"},
		{"partial error", "n,e:=syscall.Read(-1,p);if e==syscall.EAGAIN{return 0,e};return n,e"},
		{"other slice", "b:=make([]byte,32);n,e:=syscall.Read(-1,b);if e!=nil{return 0,e};return n,nil"},
		{"overwrite", "n,e:=syscall.Read(-1,p);if e!=nil{return 0,e};n=-1;return n,nil"},
		{"sibling", "n,e:=syscall.Read(-1,p);if len(p)>2{if e!=nil{return 0,e}};return n,nil"},
		{"fake", "n,e:=read(-1,p);if e!=nil{return 0,e};return n,nil"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import("io";"syscall")
type R int
func read(fd int,p []byte)(int,error){return -1,nil}
func(R)Read(p []byte)(int,error){`+tc.body+`}
func main(){b:=make([]byte,2);io.ReadFull(R(syscall.Stdin),b)}
`)
			rejectProfiles(t, dir)
		})
	}
}

// The parent sends nothing until the worker has made progress. A raw
// blocking read on the scheduler thread would strand both processes.
// Keep the worker blocked on a channel across the first read and let it
// finish during a later file operation.
func TestFileScheduler(t *testing.T) {
	t.Run("direct", func(t *testing.T) { checkFileScheduler(t, "", "") })
	// A second timer outlives the entire test. Waiting for all timers
	// before reading or waiting for input before running a timer hangs.
	t.Run("timers", func(t *testing.T) {
		checkFileScheduler(t, `import "time"
func idle(c chan int){time.Sleep(time.Hour);c<-0}`, "time.Sleep(10*time.Millisecond)")
	})
}

func checkFileScheduler(t *testing.T, extra, delay string) {
	t.Helper()
	dir := setup(t)
	var launch string
	if extra != "" {
		launch = "stop:=make(chan int);go idle(stop)"
	}
	write(t, dir, "relay/read.go", `package relay
import "syscall"
func Read(b []byte)(int,error){return syscall.Read(0,b)}`)
	write(t, dir, "main.go", `package main
import("example.org/check/relay";"syscall")
`+extra+`
func worker(c chan int){
 `+delay+`
 println("ready")
 n:=<-c
 c<-n+1
}
func main(){
 c:=make(chan int)
 go worker(c)
 `+launch+`
 b:=make([]byte,1)
 n,e:=relay.Read(b)
 if n!=1||e!=nil{return}
 c<-int(b[0])
 b[0]=byte(<-c)
 m,w:=syscall.Write(1,b)
 if w!=nil||m!=1{return}
 k,r:=relay.Read(b)
 if k==0&&r==nil{println("done")}
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		out, tail := inputAfter(t, "ready\n", 41, filepath.Join(dir, "app"))
		if out != "*" || tail != "done\n" {
			t.Fatalf("%v: stdout %q stderr %q", flags, out, tail)
		}
	}
}

// Keep stdin open but empty until the workers report progress. A
// scheduler blocked in read on its only M cannot reach the marker.
func inputAfter(t *testing.T, marker string, input byte, program string, args ...string) (stdout, stderr string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := testenv.CommandContext(t, ctx, program, args...)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	log, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// A tracer may exit before the traced process drops its pipe.
	stop := context.AfterFunc(ctx, func() { in.Close(); log.Close() })
	defer stop()
	first := make([]byte, len(marker))
	_, readErr := io.ReadFull(log, first)
	_, writeErr := in.Write([]byte{input})
	in.Close()
	tail, tailErr := io.ReadAll(log)
	err = cmd.Wait()
	if readErr != nil || writeErr != nil || tailErr != nil || err != nil || string(first) != marker {
		t.Fatalf("%v: marker %q want %q stdin %v stderr %q stdout %q read %v/%v wait %v", cmd.Args, first, marker, writeErr, tail, out.Bytes(), readErr, tailErr, err)
	}
	return out.String(), string(tail)
}

// A runnable worker cannot be drained before a blocking system call.
// The same helper must be available for a later computation, with no
// stale association to main or the previous buffer.
func TestFileHelperReuse(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
const iterations = 1<<20
func work(out chan int,n int){
	for i:=range iterations{n+=i}
	out<-n
}
func poll(stop chan int){
	for {select {case <-stop:return;default:}}
}
func main(){
	out:=make(chan int)
	stop:=make(chan int)
	go poll(stop)
	b:=make([]byte,1)
	for range 64 {
		n,e:=syscall.Read(0,b)
		if n!=1||e!=nil{return}
		b[0]++
		m,err:=syscall.Write(1,b)
		if m!=1||err!=nil{return}
	}
	for i:=range 4{go work(out,i)}
	total:=0
	for range 4{n:=<-out;total+=n}
	stop<-1
	if total==2*iterations*(iterations-1)+6{println("ok")}
}`)
	run := func(t *testing.T, program string, args ...string) (string, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		cmd := testenv.CommandContext(t, ctx, program, args...)
		cmd.Stdin = strings.NewReader(strings.Repeat("A", 64))
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	app := filepath.Join(dir, "app")
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		if out, err := run(t, app); err != nil || out != strings.Repeat("B", 64)+"ok\n" {
			t.Fatalf("%v: %v %q", flags, err, out)
		}
	}
	t.Run("thread unavailable", func(t *testing.T) {
		requireWorkerTrace(t)
		trace := filepath.Join(dir, "trace")
		out, err := run(t, "strace", "-qq", "-o", trace, "-e", "trace=clone", "-e", "inject=clone:error=EAGAIN:when=1+", app)
		if log, readErr := os.ReadFile(trace); readErr != nil || !bytes.Contains(log, []byte("EAGAIN")) {
			t.Fatalf("missing thread failure: %v %s", readErr, log)
		}
		if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 || out != "" {
			t.Fatalf("want fatal exit before I/O, got %v %q", err, out)
		}
	})
}

// A failed file operation returns through main's ordinary error path.
// The scheduler still owns every blocked sender and every buffered
// message. No sender may lose its payload at the file wait boundary.
func TestFileCancellation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func deliver(out chan *int,i int){
 p:=new(int)
 *p=i+1
 out<-p
}
func main(){
 out:=make(chan *int,3)
 for i:=range 65{go deliver(out,i)}
 b:=make([]byte,1)
 n,e:=syscall.Read(-1,b)
 if n==-1&&e==syscall.EBADF{println("ok")}
}`)
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		out, err := testenv.CommandContext(t, ctx, filepath.Join(dir, "app")).CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("%v: %v %q", flags, err, out)
		}
		var seen [65]bool
		stats, err := readLedger(bytes.NewReader(out), "ok\n", func(g generation, value uint64) {
			if g.size != 8 {
				return
			}
			if value == 0 || value > uint64(len(seen)) || seen[value-1] {
				t.Fatalf("invalid or duplicate payload %d", value)
			}
			seen[value-1] = true
		})
		if err != nil || stats.peakObjects < uint64(len(seen)) {
			t.Fatalf("%v: %+v %v", flags, stats, err)
		}
		for i, released := range seen {
			if !released {
				t.Errorf("missing release for payload %d", i+1)
			}
		}
	}
}

func TestFileTransitions(t *testing.T) {
	const wait = "ownershipWaitFile()\n\tn := ownershipSysRead(fd, p)\n\townershipEndFile()"
	const after = "ownershipPark(status)"
	const before = "ownershipPark(_Gsyscall)"
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"missing wait", wait, "n:=ownershipSysRead(fd,p);ownershipEndFile()", "unexpected file operation runtime.ownershipSysRead"},
		{"duplicate wait", wait, "ownershipWaitFile();" + wait, "unexpected file operation runtime.ownershipWaitFile"},
		{"wrong operation", wait, "ownershipWaitFile();n:=ownershipSysWrite(fd,p);ownershipEndFile()", "unexpected file operation runtime.ownershipSysWrite"},
		{"missing result", wait + "\n\treturn ownershipFileResult(n, len(p), table)", wait + `;return n,"",""`, "missing file operation runtime.ownershipFileResult"},
		{"missing completion", wait, "ownershipWaitFile();n:=ownershipSysRead(fd,p)", "unexpected file operation runtime.ownershipFileResult"},
		{"missing park", before, "", "missing file operation runtime.ownershipPark"},
		{"duplicate park", before, before + ";" + before, "unexpected file operation runtime.ownershipPark"},
		{"missing return park", after, "_ = status", "missing file operation runtime.ownershipPark"},
		{"duplicate return park", after, after + ";" + after, "unexpected file operation runtime.ownershipPark"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "syscall"
func main(){p:=make([]byte,1);n,e:=syscall.Read(-1,p);println(n,e==nil)}`)
			overlay := runtimeSourceOverlay(t, "ownership_file_linux_amd64.go", [2]string{tc.old, tc.replacement})
			out, err := build(t, dir, "-ownership", overlay)
			if err == nil || !strings.Contains(out, "ownership: "+tc.want) {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}

func TestErrnoMatch(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/target.go", `package leaf
import "errors"
func Target(ok bool)error{if ok{return errors.ErrUnsupported};return nil}
func Equal(a,b error)bool{return a==b}`)
	write(t, dir, "main.go", `package main
import("errors";"syscall";"example.org/check/leaf")
func main(){
 t:=leaf.Target(true)
 u:=leaf.Target(false)
 p:=make([]byte,1)
 _,err:=syscall.Read(-1,p)
 if !errors.Is(syscall.ENOSYS,errors.ErrUnsupported)||errors.Is(errors.ErrUnsupported,syscall.ENOSYS){return}
 if !errors.Is(syscall.ENOTSUP,t)||!errors.Is(syscall.EOPNOTSUPP,t)||errors.Is(syscall.EOPNOTSUPP,u){return}
 if t==syscall.ENOTSUP||leaf.Equal(syscall.ENOSYS,t)||errors.Is(err,errors.ErrUnsupported){return}
 if !errors.Is(t,errors.ErrUnsupported)||errors.Is(u,errors.ErrUnsupported){return}
 if errors.Is(syscall.ENOSYS,t){println(t.Error())}
}`)
	checkProfiles(t, dir, "unsupported operation\n")
}

func TestErrnoStatus(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func main(){
 for i:=range 4096{
 e:=syscall.Errno(i)
 if e.Temporary(){println(i,e.Timeout())}
 }
}`)
	checkProfiles(t, dir, "4 false\n11 true\n23 false\n24 false\n110 true\n")
}

// A read while a worker polls requires a helper. If only one helper
// could be created for computation, it must be reused. Even after two
// failed optional starts the required read must try immediately.
func TestComputeHelperReuse(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func work(c chan int,n int) {
 for i:=range 1<<20 {n+=i}
 c<-n
}
func poll(c chan int) {
 for {select{case <-c:return;default:}}
}
func main(){
 c:=make(chan int)
 for i:=range 4 {go work(c,i)}
 stop:=make(chan int)
 go poll(stop)
 total:=0
 for range 4{n:=<-c;total+=n}
 if total!=2*(1<<20)*(1<<20-1)+6{return}
 b:=make([]byte,1)
 n,err:=syscall.Read(0,b)
 if n==1 && err==nil && b[0]==42{println("ok")}
 stop<-1
}`)
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, tc := range []struct {
		name, fail string
		failures   int
	}{
		{"reuse", "2+", 1},
		{"retry", "1..2", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			trace := filepath.Join(t.TempDir(), "trace")
			cmd := testenv.CommandContext(t, ctx, "strace", "-qq", "-f", "-o", trace, "-e", "trace=clone,read", "-e", "inject=clone:error=EAGAIN:when="+tc.fail, filepath.Join(dir, "app"))
			cmd.Stdin = strings.NewReader("*")
			out, err := cmd.CombinedOutput()
			data, readErr := os.ReadFile(trace)
			log := string(data)
			if err != nil || string(out) != "ok\n" || readErr != nil || strings.Count(log, "clone(") != tc.failures+1 || strings.Count(log, "EAGAIN") != tc.failures || strings.Count(log, "read(0,") != 1 {
				t.Fatalf("run %v %q, trace %v\n%s", err, out, readErr, log)
			}
		})
	}
}

// Main must stay parked in read until all eight computations finish.
// The descriptor thread holds no compute permit. It must remain
// separate from every computation, even when the last clone fails.
func TestFileDuringBatch(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("syscall";"time")
func idle(c chan int){time.Sleep(time.Hour);c<-1}
func work(out chan int,n int){
 for i:=range 1<<20 {n+=i}
 println("job")
 out<-n
}
func main(){
 stop:=make(chan int)
 go idle(stop)
 c:=make(chan int,8)
 for i:=range 8 {go work(c,i)}
 b:=make([]byte,1)
 n,err:=syscall.Read(0,b)
 if n!=1||err!=nil||b[0]!=42{return}
 total:=0
 for range 8{v:=<-c;total+=v}
 if total==4*(1<<20)*(1<<20-1)+28{println("ok")}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, tc := range []struct {
			procs   string
			compute int
			fail    bool
		}{
			{"1", 1, false},
			{"2", 2, false},
			{"3", 3, false},
			{"4", 4, false},
			{"8", 8, false},
			{"8", 7, true},
		} {
			t.Setenv("GOMAXPROCS", tc.procs)
			trace := filepath.Join(t.TempDir(), "events")
			args := []string{"-ff", "-qq", "-o", trace, "-e", "trace=read,write,clone"}
			if tc.fail {
				// The first clone takes the read. The next six compute
				// workers must join before retrying the eighth worker.
				args = append(args, "-e", "inject=clone:error=EAGAIN:when=8")
			}
			args = append(args, filepath.Join(dir, "app"))
			out, tail := inputAfter(t, strings.Repeat("job\n", 8), 42, "strace", args...)
			if out != "" || tail != "ok\n" {
				t.Fatalf("%v %+v: stdout %q stderr %q", flags, tc, out, tail)
			}
			files, err := filepath.Glob(trace + ".*")
			if err != nil {
				t.Fatal(err)
			}
			var readers, workers int
			var failed bool
			for _, name := range files {
				data, err := os.ReadFile(name)
				if err != nil {
					t.Fatal(err)
				}
				read := bytes.Contains(data, []byte("read(0,"))
				work := bytes.Contains(data, []byte("job"))
				if read == work {
					t.Fatalf("%v %+v: expected either read or computation on thread %s: %s", flags, tc, name, data)
				}
				if read {
					readers++
				} else {
					workers++
				}
				failed = failed || bytes.Contains(data, []byte("EAGAIN"))
			}
			if readers != 1 || workers != tc.compute || failed != tc.fail {
				t.Fatalf("%v %+v: readers=%d workers=%d failed=%t", flags, tc, readers, workers, failed)
			}
		}
	}
}

// A large computation can overlap a descriptor call without a timer or
// polling loop. With no helper available it must still run to completion
// before main enters the kernel. The parent supplies input only after
// receiving the worker's marker.
func TestComputeFileOverlap(t *testing.T) {
	requireWorkerTrace(t)
	const src = `package main
import "syscall"
func work(in chan int,out chan int){
 n:=0
 START
 for i:=range 1<<20{n+=i}
 println("job")
 out<-n
}
func main(){
 in:=make(chan int,1)
 out:=make(chan int,1)
 in<-1
 go work(in,out)
 b:=make([]byte,1)
 n,err:=syscall.Read(0,b)
 if n!=1||err!=nil||b[0]!=42{return}
 v:=<-out
 if v==(1<<20)*(1<<20-1)/2+1{println("ok")}
}`
	for _, tc := range []struct{ name, start string }{
		{"launch", "n=1"},
		{"resume", "n=<-in"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", strings.Replace(src, "START", tc.start, 1))
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				for _, fail := range []bool{false, true} {
					trace := filepath.Join(t.TempDir(), "events")
					args := []string{"-ff", "-qq", "-o", trace, "-e", "trace=read,write,clone"}
					if fail {
						args = append(args, "-e", "inject=clone:error=EAGAIN")
					}
					out, tail := inputAfter(t, "job\n", 42, "strace", append(args, filepath.Join(dir, "app"))...)
					if out != "" || tail != "ok\n" {
						t.Fatalf("stdout %q stderr %q", out, tail)
					}
					files, err := filepath.Glob(trace + ".*")
					if err != nil || len(files) != 2 && !fail || len(files) != 1 && fail {
						t.Fatalf("failure=%t: %q %v", fail, files, err)
					}
					reads := 0
					for _, file := range files {
						data, err := os.ReadFile(file)
						if err != nil {
							t.Fatal(err)
						}
						count := bytes.Count(data, []byte("read(0,"))
						reads += count
						if count > 0 && (bytes.Contains(data, []byte("job")) != fail || bytes.Contains(data, []byte("EAGAIN")) != fail) {
							t.Fatalf("failure=%t: wrong read thread: %s", fail, data)
						}
					}
					if reads != 1 {
						t.Fatalf("got %d reads", reads)
					}
				}
			}
		})
	}
}

// A single worker never needs a second compute thread. Failed file
// starts must still consume the backoff even without a compute request.
func TestComputeFileRetry(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func work(in <-chan int,out chan<- int){
 for range 5{
  n:=<-in
  for j:=range 1<<20 {n+=j}
  out<-n
 }
}
func main(){
 in:=make(chan int,1)
 out:=make(chan int,1)
 go work(in,out)
 b:=make([]byte,1)
 for i:=range 5 {
  in<-i
  n,err:=syscall.Read(0,b)
  if n!=1||err!=nil||int(b[0])!=65+i{return}
  v:=<-out
  if v!=i+(1<<20)*(1<<20-1)/2{return}
 }
 println("ok")
}`)
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	trace := filepath.Join(dir, "trace")
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := testenv.CommandContext(t, ctx, "strace", "-qq", "-o", trace, "-e", "trace=clone,read", "-e", "inject=clone:error=EAGAIN:when=1..2", filepath.Join(dir, "app"))
	cmd.Stdin = strings.NewReader("ABCDE")
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "ok\n" {
		t.Fatalf("run: %v %q", err, out)
	}
	data, err := os.ReadFile(trace)
	// Two failed starts, one skipped attempt, then one helper for
	// both remaining reads. Only the primary thread is traced.
	if err != nil || bytes.Count(data, []byte("clone(")) != 3 || bytes.Count(data, []byte("EAGAIN")) != 2 || bytes.Count(data, []byte("read(0,")) != 3 {
		t.Fatalf("retry: %v %s", err, data)
	}
}
