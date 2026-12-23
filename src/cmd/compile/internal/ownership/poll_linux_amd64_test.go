// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"context"
	"internal/testenv"
	"os"
	"path/filepath"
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
