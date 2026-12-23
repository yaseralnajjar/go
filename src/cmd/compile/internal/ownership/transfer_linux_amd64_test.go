// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Explicit offsets advance independently of the open file description.
// Tee leaves the source pipe intact and splice consumes its copy.
func TestTransferOffsets(t *testing.T) {
	dir := setup(t)
	write(t, dir, "data", "example data")
	write(t, dir, "main.go", `package main
import "syscall"
func main(){
 fd,e:=syscall.Open(`+strconv.Quote(filepath.Join(dir, "data"))+`,syscall.O_RDWR,0)
 if e!=nil{return}
 defer syscall.Close(fd)
 var a,b [2]int
 r:=syscall.Pipe(a[:]);s:=syscall.Pipe2(b[:],syscall.O_CLOEXEC)
 if r!=nil||s!=nil{return}
 pos:=int64(2)
 n,e:=syscall.Sendfile(a[1],fd,&pos,7)
 if e!=nil||n!=7{return}
 m,e:=syscall.Tee(a[0],b[1],4,0)
 if e!=nil||m!=4{return}
 output:=int64(15)
 l,e:=syscall.Splice(b[0],nil,fd,&output,4,0)
 if e!=nil{return}
 syscall.Close(a[1]);syscall.Close(b[1])
 buf:=make([]byte,7)
 x,e:=syscall.Read(a[0],buf)
 if e!=nil{return}
 println(n,m,l,x,pos,output,buf[0],buf[6])
 p,e:=syscall.Seek(fd,0,1)
 if e!=nil{return}
 k,e:=syscall.Pread(fd,buf,15)
 if e!=nil{return}
 println(p,k,buf[0],buf[3])
 z:=syscall.Ftruncate(fd,12)
 wide,e:=syscall.Seek(fd,1<<33,0)
 println(z==nil,wide,e==nil)
 a1:=syscall.Fsync(fd);a2:=syscall.Fdatasync(fd);a3:=syscall.SyncFileRange(fd,0,0,0)
 println(a1==nil,a2==nil,a3==nil)
 syscall.Close(a[0]);syscall.Close(b[0])
}`)
	checkProfiles(t, dir, "7 4 4 7 9 19 97 100\n0 4 97 108\ntrue 8589934592 true\ntrue true true\n")
}

// The worker can be suspended while the kernel holds its stack offset.
// With only one compute slot the sender must still be able to run.
func TestTransferWorker(t *testing.T) {
	dir := setup(t)
	write(t, dir, "data", "go!")
	write(t, dir, "main.go", `package main
import ("syscall";"time")
func read(c chan int, pipe, fd int) {
 pos:=int64(3)
 n,err:=syscall.Splice(pipe,nil,fd,&pos,9,0)
 if err!=nil||n!=3{c<- -1;return}
 c<-int(pos)
}
func main(){
 fd,e:=syscall.Open(`+strconv.Quote(filepath.Join(dir, "data"))+`,syscall.O_RDWR,0)
 if e!=nil{return}
 defer syscall.Close(fd)
 var p [2]int
 err:=syscall.Pipe(p[:])
 if err!=nil{return}
 c:=make(chan int)
 go read(c,p[0],fd)
 time.Sleep(2*time.Millisecond)
 n,w:=syscall.Sendfile(p[1],fd,nil,9)
 syscall.Close(p[1])
 end:=<-c
 syscall.Close(p[0])
 off,r:=syscall.Seek(fd,0,1)
 println(n,w==nil,end,off,r==nil)
 syscall.Ftruncate(fd,3)
}`)
	checkProfiles(t, dir, "3 true 6 3 true\n")
}

func TestTransferErrors(t *testing.T) {
	dir := setup(t)
	write(t, dir, "data", "a")
	write(t, dir, "main.go", `package main
import "syscall"
func main(){
 fd,e:=syscall.Open(`+strconv.Quote(filepath.Join(dir, "data"))+`,syscall.O_RDONLY,0)
 if e!=nil{return}
 defer syscall.Close(fd)
 var p [2]int
 p[0]=51;p[1]=52
 x:=syscall.Pipe(p[:1]);y:=syscall.Pipe2(p[:],-1)
 println(x==syscall.EINVAL,y==syscall.EINVAL,p[0],p[1])
 z:=syscall.Pipe(p[:])
 if z!=nil{return}
 pos:=int64(1)
 n,r:=syscall.Sendfile(p[1],fd,&pos,10)
 println(n,r==nil,pos)
 syscall.Close(p[0])
 pos=0
 m,w:=syscall.Sendfile(p[1],fd,&pos,10)
 println(m,w==syscall.EPIPE,pos)
 syscall.Close(p[1])
 off,f:=syscall.Seek(-1,1<<34,0)
 a:=syscall.Fallocate(-1,0,0,4096)
 b,g:=syscall.Splice(-1,&pos,-1,nil,1,0)
 println(off,f==syscall.EBADF,a==syscall.EBADF,b,g==syscall.EBADF,pos)
}`)
	checkProfiles(t, dir, "true true 51 52\n0 true 1\n-1 true 0\n-1 true true -1 true 0\n")
}

func TestTransferContract(t *testing.T) {
	for _, tc := range []struct{ name, body, pkg, file, from, to, want string }{
		{"overlap", "var p int64;syscall.Splice(-1,&p,-1,&p,1,0)", "", "", "", "", "overlapping exclusive borrows"},
		{"layout", "syscall.Sendfile(-1,-1,nil,1)", "syscall", "ownership_linux_amd64.go", "infd int, offset *int64", "infd int, offset *uint64", "invalid file buffer or result type for syscall.Sendfile"},
		{"signal", "syscall.Sendfile(-1,-1,nil,1)", "runtime", "ownership_transfer_linux_amd64.go", "ownershipIgnorePipe()\n\tn := ownershipSysSendfile", "n := ownershipSysSendfile", "unexpected file operation runtime.ownershipSysSendfile"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "syscall"
func main(){`+tc.body+`}`)
			flags := []string{"-ownership"}
			if tc.pkg != "" {
				flags = append(flags, packageSourceOverlay(t, tc.pkg, tc.file, [2]string{tc.from, tc.to}))
			}
			if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "ownership: "+tc.want) {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}

// A method contract names an explicit argument, independent of the
// receiver that is added when lowering a method expression.
func TestMethodCountTransfer(t *testing.T) {
	const transport = `package transport
import ("io";"syscall")
type FD int
func(fd FD) Read(p []byte)(int,error){return syscall.Read(int(fd),p)}
func(fd FD) ReadInto(spare,target []byte)(int,error){return syscall.Read(int(fd),target)}
func Receive(r io.Reader, p []byte)(int,error){return r.Read(p)}
type Stream struct{ Input io.Reader }
`
	const header = `package main
import ("example.org/check/transport";"syscall")
func main(){
 var f [2]int
 if syscall.Pipe(f[:])!=nil{return}
 defer syscall.Close(f[0])
 defer syscall.Close(f[1])
 data:=[]byte("hello");w,x:=syscall.Write(f[1],data)
 if x!=nil||w!=5{return}
 fd:=transport.FD(f[0])
 p:=make([]byte,16)
`
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"stored", "s:=transport.Stream{Input:fd};r:=s.Input;n,e:=transport.Receive(r,p);if e!=nil{return};println(len(p[:n]))", true},
		{"second", "q:=make([]byte,2);n,e:=fd.ReadInto(q,p);if e!=nil{return};println(len(p[:n]))", true},
		{"other argument", "q:=make([]byte,2);n,e:=fd.ReadInto(q,p);if e!=nil{return};println(len(q[:n]))", false},
		{"failure", "n,_:=fd.Read(p);println(len(p[:n]))", false},
		{"other status", "n,_:=fd.Read(p);if x!=nil{return};println(len(p[:n]))", false},
		{"changed header", "n,e:=fd.Read(p);if e!=nil{return};p=p[:0];println(len(p[:n]))", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "transport/transport.go", transport)
			write(t, dir, "main.go", header+tc.body+"}")
			if tc.valid {
				checkProfiles(t, dir, "5\n")
			} else {
				rejectProfilesWith(t, dir, "runtime.panicBounds")
			}
		})
	}
}
