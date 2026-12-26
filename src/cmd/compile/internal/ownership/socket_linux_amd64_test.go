// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"strings"
	"testing"
)

// The worker borrows a live buffer across a blocking read and transfers
// the view to main after EOF. The writer uses a duplicate of the socket
// and closes the original before sending. No host listener is needed.
func TestSocketRelay(t *testing.T) {
	dir := setup(t)
	write(t, dir, "relay/read.go", `package relay
import "syscall"
func Read(fd int,p []byte)(int,error){return syscall.Read(fd,p)}
`)
	write(t, dir, "main.go", `package main
import("syscall";"example.org/check/relay";"time")
func recv(fd int, c chan []byte) {
 p:=make([]byte,4101)
 n,e:=relay.Read(fd,p)
 if e!=nil||n!=1 {syscall.Close(fd); c<-p[:0];return}
 k,x:=relay.Read(fd,p[1:])
 if k!=0||x!=nil {syscall.Close(fd); c<-p[:0];return}
 syscall.Close(fd)
 c<-p[:n]
}
func main(){
 pair,e:=syscall.Socketpair(syscall.AF_UNIX,syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC,0)
 if e!=nil {return}
 fd,r:=syscall.Dup(pair[0])
 if r!=nil{return}
 a:=syscall.Dup2(fd,pair[0])
 if a!=nil{return}
 b:=syscall.Dup3(fd,pair[0],syscall.O_CLOEXEC)
 if b!=nil{return}
 syscall.Close(pair[0])
 c:=make(chan []byte)
 go recv(pair[1],c)
 time.Sleep(time.Millisecond)
 n,w:=syscall.Write(fd,[]byte{42})
 if w!=nil||n!=1 {return}
 x:=syscall.Shutdown(fd,syscall.SHUT_WR)
 if x!=nil{return}
 syscall.Close(fd)
 data:=<-c
 if len(data)==1&&data[0]==42 {println("ok")}
}`)
	checkProjection(t, dir, 4101, 1)
}

func TestSocketControls(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func main(){
 fd,e:=syscall.Socket(syscall.AF_UNIX,syscall.SOCK_STREAM,0)
 if e!=nil{return}
 s:=syscall.SetsockoptInt(fd,syscall.SOL_SOCKET,syscall.SO_KEEPALIVE,1)
 n,g:=syscall.GetsockoptInt(fd,syscall.SOL_SOCKET,syscall.SO_KEEPALIVE)
 typ,t:=syscall.GetsockoptInt(fd,syscall.SOL_SOCKET,syscall.SO_TYPE)
 println(s==nil,n,g==nil,typ==syscall.SOCK_STREAM,t==nil)
 x:=syscall.Dup2(fd,fd)
 y:=syscall.Dup3(fd,fd,0)
 println(x==nil,y==syscall.EINVAL)
 syscall.Close(fd)
 bad,a:=syscall.Socketpair(-1,syscall.SOCK_STREAM,0)
 d,b:=syscall.Socket(-1,syscall.SOCK_STREAM,0)
 println(bad[0],bad[1],a==syscall.EAFNOSUPPORT,d,b!=nil)
 l:=syscall.Listen(-1,1)
 h:=syscall.Shutdown(-1,syscall.SHUT_WR)
 v,k:=syscall.GetsockoptInt(-1,syscall.SOL_SOCKET,syscall.SO_TYPE)
 z:=syscall.SetsockoptInt(-1,syscall.SOL_SOCKET,syscall.SO_KEEPALIVE,1)
 println(l==syscall.EBADF,h==syscall.EBADF,v,k==syscall.EBADF,z==syscall.EBADF)
}`)
	checkProfiles(t, dir, "true 1 true true true\ntrue true\n0 0 true -1 true\ntrue true 0 true true\n")
}

func TestSocketErrorIdentity(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func main(){
 fd,e:=syscall.Socket(syscall.AF_INET6,syscall.SOCK_STREAM,0)
 if e!=nil{println(fd,e==syscall.EAFNOSUPPORT,e.Error())}
}`)
	overlay := packageSourceOverlay(t, "syscall", "ownership_linux_amd64.go", [2]string{"var SocketDisableIPv6 bool", "var SocketDisableIPv6 = true"})
	for _, flag := range []string{"-gcflags=all=", "-gcflags=all=-N -l"} {
		if out := descriptorProgram(t, dir, "-ownership", flag, overlay); string(out) != "-1 true address family not supported by protocol\n" {
			t.Fatalf("disabled IPv6 returned %q", out)
		}
	}
}

func TestSocketContract(t *testing.T) {
	for _, tc := range []struct{ name, pkg, file, from, to, want string }{
		{"event layout", "syscall", "ztypes_linux_amd64.go", "Events uint32\n\tFd     int32\n\tPad    int32", "Events uint32\n\tFd     int32\n\tPad    uint32", "invalid file buffer or result type for syscall.Epoll"},
		{"event capacity", "runtime", "ownership_socket_linux_amd64.s", "MOVQ CX, DX // maxevents", "MOVQ DI, DX", "runtime.ownershipSysEpollWait"},
		{"event operation", "runtime", "ownership_socket_linux_amd64.s", "$233, AX // epoll_ctl", "$232, AX", "runtime.ownershipSysEpollCtl"},
		{"mask size", "syscall", "ztypes_linux_amd64.go", "Bits [16]int64", "Bits [15]int64", "invalid file buffer or result type for syscall.Select"},
		{"timeout layout", "syscall", "ztypes_linux_amd64.go", "Sec  int64\n\tUsec int64", "Sec  int64\n\tUsec uint64", "invalid file buffer or result type"},
		{"timeout address", "runtime", "ownership_socket_linux_amd64.s", "MOVQ SI, R8 // select timeout", "MOVQ DI, R8", "runtime.ownershipSysSelect"},
		{"address size", "runtime", "ownership_socket_linux_amd64.s", "$112, (CX) // sizeof(RawSockaddrAny)\n\tMOVQ DI, R10", "$128, (CX)\n\tMOVQ DI, R10", "runtime.ownershipSysAccept4"},
		{"accept flags", "runtime", "ownership_socket_linux_amd64.s", "$288, AX // accept4", "$43, AX // accept", "runtime.ownershipSysAccept4"},
		{"swapped query", "runtime", "ownership_socket_linux_amd64.s", "$51, AX // getsockname", "$52, AX // getpeername", "runtime.ownershipSysGetsockname"},
		{"unchecked family", "runtime", "ownership_socket_linux_amd64.go", "n := ownershipSysGetpeername(fd, &addr, &size)\n\townershipEndFile()\n\t_, text, tag := ownershipFileResult(n, 0, table)\n\townershipSocketAddress(n, &addr)", "n := ownershipSysGetpeername(fd, &addr, &size)\n\townershipEndFile()\n\t_, text, tag := ownershipFileResult(n, 0, table)", "runtime.ownershipSocketAddress"},
		{"short address", "runtime", "ownership_socket_linux_amd64.s", "$16, DX // sizeof(sockaddr_in4)\n\tMOVL $49", "$8, DX\n\tMOVL $49", "runtime.ownershipSysBindInet4"},
		{"long address", "runtime", "ownership_socket_linux_amd64.s", "$28, DX // sizeof(sockaddr_in6)\n\tMOVL $42", "$32, DX\n\tMOVL $42", "runtime.ownershipSysConnectInet6"},
		{"address layout", "syscall", "ztypes_linux_amd64.go", "Zero   [8]uint8", "Zero   [7]uint8", "invalid file buffer or result type"},
		{"timeout size", "runtime", "ownership_socket_linux_amd64.s", "$16, R8 // sizeof(timeval)", "$32, R8", "runtime.ownershipSysSetsockoptTimeval"},
		{"pair", "syscall", "ownership_linux_amd64.go", "func Socketpair(domain, typ, proto int) ([2]int, error)", "func Socketpair(domain, typ, proto int) ([2]uint, error)", "invalid file buffer or result type"},
		{"option", "syscall", "ownership_linux_amd64.go", "func GetsockoptInt(fd, level, opt int)", "func GetsockoptInt(fd, level, opt uint)", "invalid file buffer or result type for syscall.GetsockoptInt"},
		{"immediate bypass", "runtime", "ownership_epoll_linux_amd64.go", "ownershipImmediateFile()\n\tn := ownershipSysEpollCreate1(flag)", "ownershipWaitFile()\n\tn := ownershipSysEpollCreate1(flag)", "unexpected file operation runtime.ownershipWaitFile"},
		{"immediate blocking operation", "runtime", "ownership_socket_linux_amd64.go", "ownershipWaitFile()\n\tn := ownershipSysListen(fd, backlog)", "ownershipImmediateFile()\n\tn := ownershipSysListen(fd, backlog)", "unexpected file operation runtime.ownershipImmediateFile"},
		{"blocking bypass", "runtime", "ownership_socket_linux_amd64.go", "ownershipWaitFile()\n\tn := ownershipSysListen(fd, backlog)", "ownershipWaitPoll(true)\n\tn := ownershipSysListen(fd, backlog)", "unexpected file operation runtime.ownershipWaitPoll"},
		{"poll bypass", "runtime", "ownership_epoll_linux_amd64.go", "ownershipWaitPoll(msec == 0)", "ownershipWaitFile()", "unexpected file operation runtime.ownershipWaitFile"},
		{"wrong call", "runtime", "ownership_socket_linux_amd64.go", "n := ownershipSysShutdown(fd, how)", "n := ownershipSysListen(fd, how)", "unexpected file operation runtime.ownershipSysListen"},
		{"missing resume", "runtime", "ownership_socket_linux_amd64.go", "ownershipSysListen(fd, backlog)\n\townershipEndFile()", "ownershipSysListen(fd, backlog)", "unexpected file operation runtime.ownershipFileResult"},
		{"number", "runtime", "ownership_socket_linux_amd64.s", "$48, AX // shutdown", "$50, AX // shutdown", "runtime.ownershipSysShutdown"},
		{"size", "runtime", "ownership_socket_linux_amd64.s", "$4, R8", "$8, R8", "runtime.ownershipSysSetsockoptInt"},
		{"pointer", "runtime", "ownership_socket_linux_amd64.s", "MOVQ SI, R8 // option length", "MOVQ DI, R8", "runtime.ownershipSysGetsockoptInt"},
		{"capacity", "runtime", "ownership_file_linux_amd64.s", "MOVQ CX, DX\n\tTESTQ DX, DX\n\tCMOVQEQ SP, SI\n\tXORL AX, AX", "MOVQ DI, DX\n\tTESTQ DX, DX\n\tCMOVQEQ SP, SI\n\tXORL AX, AX", "runtime.ownershipSysRead"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "syscall"
func main(){
 var a syscall.SockaddrInet4
 var b syscall.SockaddrInet6
 syscall.Bind(-1,&a)
 syscall.Connect(-1,&b)
 var tv syscall.Timeval
 var r syscall.FdSet
 var event syscall.EpollEvent
 syscall.EpollCreate1(0)
 syscall.EpollCtl(-1,syscall.EPOLL_CTL_ADD,0,&event)
 events:=make([]syscall.EpollEvent,1)
 syscall.EpollWait(-1,events,0)
 syscall.Select(1,&r,nil,nil,&tv)
 syscall.SetsockoptTimeval(0,syscall.SOL_SOCKET,syscall.SO_RCVTIMEO,&tv)
 syscall.Socketpair(1,1,0)
 defer func(){if recover()!=nil{}}()
 _,_,_ = syscall.Accept4(0,0)
 _,_ = syscall.Getsockname(0)
 _,_ = syscall.Getpeername(0)
 syscall.Listen(0,1)
 syscall.Shutdown(0,1)
 syscall.GetsockoptInt(0,1,2)
 syscall.SetsockoptInt(0,1,2,1)
 p:=make([]byte,1)
 syscall.Read(0,p)
}`)
			overlay := packageSourceOverlay(t, tc.pkg, tc.file, [2]string{tc.from, tc.to})
			if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "ownership:") || !strings.Contains(out, tc.want) {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}

// The worker holds the array across the readiness wait and read,
// then transfers a view to main. Verify reclamation of the original
// array, independently of the readiness result.
func TestSocketReadiness(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("syscall";"time")
func ready(fd int, done chan []byte){
 p:=make([]byte,4101)
 var r,e syscall.FdSet
 var tv syscall.Timeval
 tv.Sec=5
 r.Bits[0]=1<<uint(fd)
 n,err:=syscall.Select(64,&r,nil,&e,&tv)
 if err!=nil||n!=1||r.Bits[0]!=1<<uint(fd)||e.Bits[0]!=0 {done<-p[:0];return}
 k,x:=syscall.Read(fd,p)
 if x!=nil || k!=1 {done<-p[:0];return}
 done<-p[:k]
}
func main(){
 pair,err:=syscall.Socketpair(syscall.AF_UNIX,syscall.SOCK_STREAM,0)
 if err!=nil||pair[0]>=63{return}
 c:=make(chan []byte)
 go ready(pair[0],c)
 time.Sleep(time.Millisecond)
 syscall.Write(pair[1],[]byte{42})
 v:=<-c
 syscall.Close(pair[0])
 syscall.Close(pair[1])
 if len(v)==1&&v[0]==42{println("ok")}
}
`)
	checkProjection(t, dir, 4101, 1)
}

func TestSocketTimeout(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func main(){
 pair,e:=syscall.Socketpair(syscall.AF_UNIX,syscall.SOCK_STREAM,0)
 if e!=nil{return}
 var tv syscall.Timeval
 tv.Usec=3000
 a:=syscall.SetsockoptTimeval(pair[0],syscall.SOL_SOCKET,syscall.SO_RCVTIMEO,&tv)
 b:=syscall.SetsockoptTimeval(pair[1],syscall.SOL_SOCKET,syscall.SO_SNDTIMEO,&tv)
 if a!=nil||b!=nil{return}
 buf:=make([]byte,1)
 n,r:=syscall.Read(pair[0],buf)
 println(n,r==syscall.EAGAIN,tv.Usec)
 syscall.Close(pair[0])
 syscall.Close(pair[1])
}
`)
	checkProfiles(t, dir, "-1 true 3000\n")
}

// An asynchronous preemption signal can interrupt select in ordinary
// Go. Linux returns the remaining timeout, so retry only EINTR.
func TestSocketSets(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func main(){
 var r,w,e syscall.FdSet
 var tv syscall.Timeval
 tv.Usec=500
 for {
  n,x:=syscall.Select(1024,&r,&w,&e,&tv)
  if x==syscall.EINTR && n== -1 && tv.Sec==0 && tv.Usec>=0 && tv.Usec<=500 {continue}
  println(n,x==nil,tv.Sec,tv.Usec)
  break
 }
 tv.Usec=500
 for {
  k,y:=syscall.Select(0,nil,nil,nil,&tv)
  if y==syscall.EINTR && k== -1 && tv.Sec==0 && tv.Usec>=0 && tv.Usec<=500 {continue}
  println(k,y==nil,tv.Sec,tv.Usec)
  break
 }
 tv.Usec= -1
 j,z:=syscall.Select(0,nil,nil,nil,&tv)
 println(j,z==syscall.EINVAL)
}`)
	checkProfiles(t, dir, "0 true 0 0\n0 true 0 0\n-1 true\n")
}

// Numeric limits may be established in the borrowing package even
// when the caller passes a count that is only known at run time.
func TestSocketCountGuard(t *testing.T) {
	dir := setup(t)
	write(t, dir, "ready/wait.go", `package ready
import "syscall"
func Wait(n int)int{
 if n>=0 {
  if n<=1024{
   var r syscall.FdSet
   var tv syscall.Timeval
   k,e:=syscall.Select(n,&r,nil,nil,&tv)
   if e==nil{return k}
  }
 }
 return -1
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/ready"
func main(){println(ready.Wait(0),ready.Wait(1024),ready.Wait(1025),ready.Wait(-1))}
`)
	checkProfiles(t, dir, "0 0 -1 -1\n")
}

func TestSocketBounds(t *testing.T) {
	for _, tc := range []struct{ name, statement, want string }{
		{"mask overflow", "syscall.Select(1025,&set,nil,nil,&tv)", "argument 1 in [0, 1024]"},
		{"unknown count", "syscall.Select(k,&set,nil,nil,&tv)", "argument 1 in [0, 1024]"},
		{"mask alias", "syscall.Select(1,&set,nil,&set,&tv)", "overlapping exclusive borrows"},
		{"reassigned count", "x:=1;if k!=0{x=1025};syscall.Select(x,&set,nil,nil,&tv)", "argument 1 in [0, 1024]"},
		{"level", "syscall.SetsockoptTimeval(-1,k,syscall.SO_RCVTIMEO,&tv)", "argument 2 in [1, 1]"},
		{"option", "syscall.SetsockoptTimeval(-1,syscall.SOL_SOCKET,syscall.SO_KEEPALIVE,&tv)", "argument 3 in [20, 21]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "syscall"
func check(k int){
 var set syscall.FdSet
 var tv syscall.Timeval
 _=set
 `+tc.statement+`
}
func main(){check(1)}
`)
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || !strings.Contains(out, tc.want) {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}

// Invalid ports fail during address conversion before the kernel
// checks the descriptor. Include both endpoints of the valid interval.
func TestSocketAddress(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func main(){
 var a syscall.SockaddrInet4
 a.Addr=[4]byte{127,0,0,1}
 a.Port=0
 if e:=syscall.Bind(-1,&a);e!=syscall.EBADF{return}
 a.Port=-1
 if e:=syscall.Connect(-1,&a);e!=syscall.EINVAL{return}
 var b syscall.SockaddrInet6
 b.Port=65535
 if e:=syscall.Connect(-1,&b);e!=syscall.EBADF{return}
 b.Port=65536
 if e:=syscall.Bind(-1,&b);e!=syscall.EINVAL{return}
 println("ok")
}
`)
	checkProfiles(t, dir, "ok\n")
}

// A registration copies both data words. Changing the source must not
// change subsequent deliveries. Supply a short view with a spare slot.
func TestEpollDelivery(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func main(){
 p,err:=syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
 if err!=nil{return}
 defer syscall.Close(p)
 f,x:=syscall.Socketpair(syscall.AF_UNIX,syscall.SOCK_STREAM,0)
 if x!=nil{return}
 defer syscall.Close(f[0])
 defer syscall.Close(f[1])
 var e syscall.EpollEvent
 e.Events=syscall.EPOLLIN
 e.Fd=-7
 e.Pad=42
 if err:=syscall.EpollCtl(p,syscall.EPOLL_CTL_ADD,f[0],&e);err!=nil{return}
 e.Fd=9
 events:=make([]syscall.EpollEvent,2)
 events[1].Pad=98
 data:=make([]byte,2)
 if _,err:=syscall.Write(f[1],data);err!=nil{return}
 n,w:=syscall.EpollWait(p,events[:1],1000)
 println(n,w==nil,events[0].Fd,events[0].Pad,events[1].Pad)
 if err:=syscall.EpollCtl(p,syscall.EPOLL_CTL_MOD,f[0],&e);err!=nil{return}
 k,y:=syscall.EpollWait(p,events,1000)
 println(k,y==nil,events[0].Fd,events[0].Pad)
 if err:=syscall.EpollCtl(p,syscall.EPOLL_CTL_DEL,f[0],nil);err!=nil{return}
 j,z:=syscall.EpollWait(p,events,0)
 println(j,z==nil)
}`)
	checkProfiles(t, dir, "1 true -7 42 98\n1 true 9 42\n0 true\n")
}

func TestEpollErrors(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func main(){
 a,e:=syscall.EpollCreate(0)
 b,f:=syscall.EpollCreate1(-1)
 println(a,e==syscall.EINVAL,b,f==syscall.EINVAL)
 p,x:=syscall.EpollCreate(1)
 if x!=nil{return}
 defer syscall.Close(p)
 events:=make([]syscall.EpollEvent,1)
 n,y:=syscall.EpollWait(p,events[:0],0)
 m,z:=syscall.EpollWait(-1,events,0)
 println(n,y==syscall.EINVAL,m,z==syscall.EBADF)
}`)
	checkProfiles(t, dir, "-1 true -1 true\n-1 true -1 true\n")
}

// The worker owns the output vector while blocked in the kernel. Only
// the initialized prefix is published, but the receiver must release
// the entire backing allocation, including unreported slots.
func TestEpollTransfer(t *testing.T) {
	const source = `package main
import ("syscall";"time")
func ready(ep int, done chan []syscall.EpollEvent){
 events:=make([]syscall.EpollEvent,513)
 for {
  n,err:=syscall.EpollWait(ep,events,%d)
  if err==syscall.EINTR||n==0&&err==nil{continue}
  if err!=nil||n<0{done<-events[:0];return}
  done<-events[:n]
  return
 }
}
func main(){
 pair,err:=syscall.Socketpair(syscall.AF_UNIX,syscall.SOCK_STREAM,0)
 if err!=nil{return}
 ep,x:=syscall.EpollCreate(1)
 if x!=nil{return}
 var event syscall.EpollEvent
 event.Events=syscall.EPOLLIN
 event.Fd=-123
 event.Pad=314
 if e:=syscall.EpollCtl(ep,syscall.EPOLL_CTL_ADD,pair[0],&event);e!=nil{return}
 c:=make(chan []syscall.EpollEvent)
 go ready(ep,c)
 time.Sleep(time.Millisecond)
 syscall.Write(pair[1],[]byte{42})
 v:=<-c
 syscall.Close(pair[0])
 syscall.Close(pair[1])
 syscall.Close(ep)
 if len(v)==1&&cap(v)==513&&v[0].Fd==-123&&v[0].Pad==314&&v[0].Events==syscall.EPOLLIN{println("ok")}
}`
	// On one P a loop of immediate probes must let the timer and
	// writer make progress. A negative timeout must release the P
	// before entering the kernel.
	t.Setenv("GOMAXPROCS", "1")
	for _, timeout := range []int{-1, 0, 5000} {
		t.Run(fmt.Sprint(timeout), func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(source, timeout))
			checkProjection(t, dir, 513*12, 1)
		})
	}
}

func TestSocketResult(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func main(){
 defer func(){if recover()!=nil{println("panic")}}()
 n,a,e:=syscall.Accept(-1)
 println(n,a==nil,e==syscall.EBADF)
 fd,err:=syscall.Socket(syscall.AF_INET,syscall.SOCK_STREAM|syscall.SOCK_NONBLOCK,0)
 if err!=nil{return}
 var local syscall.SockaddrInet4
 local.Addr=[4]byte{127,0,0,1}
 if err:=syscall.Bind(fd,&local);err!=nil{return}
 if err:=syscall.Listen(fd,1);err!=nil{return}
 x,b,f:=syscall.Accept4(fd,syscall.SOCK_CLOEXEC)
 println(x,nil==b,f==syscall.EAGAIN)
 p,g:=syscall.Getpeername(fd)
 println(p==nil,g==syscall.ENOTCONN)
 if addr,ok:=p.(*syscall.SockaddrInet4);ok{println(addr.Port)}
 syscall.Close(fd)
 pair,h:=syscall.Socketpair(syscall.AF_UNIX,syscall.SOCK_STREAM,0)
 if h!=nil{return}
 peer,pe:=syscall.Getpeername(pair[0])
 query:=syscall.Getsockname
 self,se:=query(pair[1])
 println(peer!=nil,pe==nil,self!=nil,se==nil)
 if ip,ok:=peer.(*syscall.SockaddrInet6);ok{println(ip.Port)}
 syscall.Close(pair[0])
 syscall.Close(pair[1])
}`)
	checkProfiles(t, dir, "-1 true true\n-1 true true\ntrue true\ntrue true true true\n")
}

func TestSocketResultReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"indirect", "query:=syscall.Getsockname;if fd<0{query=syscall.Getpeername};b,f:=query(fd);println(b==nil,f==nil)"},
		{"compare", "b,f:=syscall.Getpeername(fd);println(a==b,f==nil)"},
		{"rebind", "a,e=syscall.Getsockname(fd);println(a==nil)"},
		{"capture", "show:=func(){println(a==nil)};show()"},
		{"escape", "if p,ok:=a.(*syscall.SockaddrInet4);ok{return p,nil}"},
		{"mutated return", "if p,ok:=a.(*syscall.SockaddrInet4);ok{p.Port++}"},
		{"else use", "if p,ok:=a.(*syscall.SockaddrInet4);ok{}else{println(p.Port)}"},
		{"rebox", "return &syscall.SockaddrInet4{},e"},
		{"unchecked", "p:=a.(*syscall.SockaddrInet4);println(p.Port)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "syscall"
func addr(fd int)(syscall.Sockaddr,error){
 a,e:=syscall.Getsockname(fd)
 `+tc.body+`
 return a,e
}
func main(){a,e:=addr(-1);println(a==nil,e==nil)}`)
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected checked rejection: %v %s", err, out)
			}
		})
	}
}

// Concrete methods retain their declaration in the method directory.
// Only the address slot changes representation before error lowering.
func TestSocketMethodResults(t *testing.T) {
	dir := setup(t)
	write(t, dir, "endpoint/query.go", `package endpoint
import "syscall"
type Descriptor int
func (d Descriptor) Local() (int, syscall.Sockaddr, string, error) {
 if d < 0 { return -1,nil,"invalid",syscall.EBADF }
 a, e := syscall.Getsockname(int(d))
 return int(d),a,"local",e
}
func Query(fd int) (syscall.Sockaddr, int, error) {
 a, e := syscall.Getsockname(fd)
 return a,fd,e
}`)
	write(t, dir, "main.go", `package main
import ("syscall";"example.org/check/endpoint")
func main() {
 bad, empty, op, err := endpoint.Descriptor(-1).Local()
 if bad != -1 || empty != nil || op != "invalid" || err != syscall.EBADF {return}
 fd,e:=syscall.Socket(syscall.AF_INET,syscall.SOCK_STREAM,0)
 if e!=nil{return}
 defer syscall.Close(fd)
 n,sa,name,status:=endpoint.Descriptor(fd).Local()
 if n!=fd || status!=nil || name!="local" {return}
 if v, ok:=sa.(*syscall.SockaddrInet4);ok {println(v.Port)}
 addr,copyFD,f:=endpoint.Query(fd)
 if copyFD!=fd || f!=nil {return}
 if v,ok:=addr.(*syscall.SockaddrInet4);ok {println(v.Port)}
}`)
	checkProfiles(t, dir, "0\n0\n")
}

func TestSocketMethodReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"fabricated", "return &syscall.SockaddrInet4{}, \"new\", nil"},
		{"materialized", "if p,ok:=a.(*syscall.SockaddrInet4);ok{p.Port=42};return a,\"local\",e"},
		{"borrowed status", "return a,label,e"},
		{"compared", "b,f:=syscall.Getsockname(int(d));println(a==b,f==nil);return a,\"local\",e"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "syscall"
type descriptor int
func (d descriptor) Local(label string)(syscall.Sockaddr,string,error) {
 a,e := syscall.Getsockname(int(d))
 if e!=nil {return a,"failed",e}
 `+tc.body+`
}
func main(){a,s,e:=descriptor(-1).Local("name");println(a==nil,s,e==nil)}`)
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected checked rejection: %v %s", err, out)
			}
		})
	}
}
