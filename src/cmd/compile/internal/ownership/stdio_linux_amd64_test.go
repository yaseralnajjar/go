// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"context"
	"fmt"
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

func standardStreams(t *testing.T, source string, run func(*testing.T, string)) {
	t.Helper()
	dir := setup(t)
	write(t, dir, "main.go", source)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		t.Log(flags)
		run(t, filepath.Join(dir, "app"))
	}
}

func TestStandardStreams(t *testing.T) {
	standardStreams(t, `package main
import ("errors";"io";"os";"syscall")
func main(){
 p:=make([]byte,1)
 z,e:=os.Stdin.Read(p[:0])
 if z!=0||e!=nil{return}
 n,err:=io.Copy(os.Stdout,os.Stdin)
 if err!=nil{return}
 k,end:=os.Stdin.Read(p)
 if k!=0||end!=io.EOF{return}
 syscall.Close(0)
 r,fail:=os.Stdin.Read(p)
 println(n,r,errors.Is(fail,syscall.EBADF))
}`, func(t *testing.T, app string) {
		data := bytes.Repeat([]byte{0, 'x', 255}, 100000)
		cmd := testenv.Command(t, app)
		cmd.Stdin = bytes.NewReader(data)
		var log bytes.Buffer
		cmd.Stderr = &log
		out, err := cmd.Output()
		if err != nil || !bytes.Equal(data, out) || log.String() != "300000 0 true\n" {
			t.Fatalf("copied %d bytes, stderr %q: %v", len(out), log.String(), err)
		}
	})
}

func TestStandardBrokenPipe(t *testing.T) {
	standardStreams(t, `package main
import "os"
func main(){
 p:=make([]byte,1)
 if len(os.Args)>1 {os.Stderr.Write(p)} else {os.Stdout.Write(p)}
}`, func(t *testing.T, app string) {
		for _, stderr := range []bool{false, true} {
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			r.Close()
			cmd := testenv.Command(t, app)
			if stderr {
				cmd.Args = append(cmd.Args, "stderr")
				cmd.Stderr = w
			} else {
				cmd.Stdout = w
			}
			err = cmd.Run()
			w.Close()
			e, ok := err.(*exec.ExitError)
			if !ok || e.Sys().(syscall.WaitStatus).Signal() != syscall.SIGPIPE {
				t.Fatalf("stderr=%t: %v", stderr, err)
			}
		}
	})
}

func TestConcurrentStandardWrites(t *testing.T) {
	standardStreams(t, `package main
import ("os";"sync")
func emit(c byte){
 p:=make([]byte,128<<10)
 for i:=range p {p[i]=c}
 os.Stdout.Write(p)
}
func main(){
 var wg sync.WaitGroup
 wg.Go(func(){emit('x')})
 wg.Go(func(){emit('y')})
 wg.Wait()
}`, func(t *testing.T, app string) {
		// Supply inherited nonblocking descriptors. Taking the Fd of a
		// pipe created by os.Pipe could restore blocking mode before exec.
		var fds [2]int
		if err := syscall.Pipe2(fds[:], syscall.O_NONBLOCK|syscall.O_CLOEXEC); err != nil {
			t.Fatal(err)
		}
		r := os.NewFile(uintptr(fds[0]), "reader")
		w := os.NewFile(uintptr(fds[1]), "writer")
		defer r.Close()
		defer w.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		cmd := testenv.CommandContext(t, ctx, app)
		cmd.Stdout = w
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		w.Close()
		out, readErr := io.ReadAll(r)
		if err := cmd.Wait(); err != nil || readErr != nil {
			t.Fatalf("read: %v, wait: %v", readErr, err)
		}
		x, y := bytes.Repeat([]byte{'x'}, 128<<10), bytes.Repeat([]byte{'y'}, 128<<10)
		if !bytes.Equal(out, append(x, y...)) && !bytes.Equal(out, append(y, x...)) {
			t.Fatalf("partial or interleaved writes (%d bytes)", len(out))
		}
	})
}

func TestStandardStreamFrames(t *testing.T) {
	standardStreams(t, `package main
import ("bufio";"encoding/json";"io";"os")
type frame struct { Bytes int }
func main(){
 if os.Stdin.Fd()!=0 || os.Stdout.Fd()!=1 || os.Stderr.Fd()!=2{return}
 if os.Stdin.Name()!="/dev/stdin" || os.Stdout.Name()!="/dev/stdout" || os.Stderr.Name()!="/dev/stderr"{return}
 r:=bufio.NewReader(os.Stdin)
 line,err:=r.ReadString(10)
 if err!=nil&&err!=io.EOF{return}
 enc:=json.NewEncoder(os.Stdout)
 if enc.Encode(frame{len(line)})!=nil{return}
 io.WriteString(os.Stderr,"done\n")
}`, func(t *testing.T, app string) {
		for _, input := range []string{"", "a\n", strings.Repeat("x", 8193)} {
			cmd := testenv.Command(t, app)
			cmd.Stdin = strings.NewReader(input)
			var log bytes.Buffer
			cmd.Stderr = &log
			got, err := cmd.Output()
			want := fmt.Sprintf("{\"Bytes\":%d}\n", len(input))
			if err != nil || string(got) != want || log.String() != "done\n" {
				t.Fatalf("input %d, stdout %q, stderr %q: %v", len(input), got, log.String(), err)
			}
		}
	})
}

// os.NewFile decides whether to poll at creation time. The writer
// stays open without supplying a byte, so a fresh readiness wait would
// hang instead of reporting the nonblocking error.
func TestStandardSetNonblock(t *testing.T) {
	standardStreams(t, `package main
import ("os";"syscall";"errors")
func main(){
 if syscall.SetNonblock(0,true)!=nil{return}
 p:=make([]byte,1)
 n,err:=os.Stdin.Read(p)
 println(n,errors.Is(err,syscall.EAGAIN))
}`, func(t *testing.T, app string) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		cmd := testenv.CommandContext(t, ctx, app)
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		defer in.Close()
		out, err := cmd.CombinedOutput()
		if err != nil || string(out) != "0 true\n" {
			t.Fatalf("SetNonblock: %v %q", err, out)
		}
	})
}

// Keep the advancing input and output headers independent. Calls made
// through the interfaces mutate the same records later used directly.
func TestBufferedStreamLoans(t *testing.T) {
	standardStreams(t, `package main
import ("bufio";"io";"os")
func main(){
 r:=bufio.NewReader(os.Stdin)
 w:=bufio.NewWriterSize(os.Stdout,7)
 var src io.Reader=r
 var dst io.Writer=w
 p:=make([]byte,64)
 n,e:=src.Read(p)
 if e!=nil && e!=io.EOF{return}
 m,f:=dst.Write(p[:n])
 if m!=n || f!=nil{return}
 if w.Flush()!=nil{return}
 println(n,r.Buffered(),w.Buffered())
}`, func(t *testing.T, app string) {
		for _, n := range []int{0, 1, 6, 7, 8, 64, 128} {
			input := strings.Repeat("x", n)
			cmd := testenv.Command(t, app)
			cmd.Stdin = strings.NewReader(input)
			var log bytes.Buffer
			cmd.Stderr = &log
			got, err := cmd.Output()
			count := min(n, 64)
			if err != nil || string(got) != input[:count] || log.String() != fmt.Sprintln(count, n-count, 0) {
				t.Fatalf("size %d: got %q, stderr %q, %v", n, got, log.String(), err)
			}
		}
	})
}
