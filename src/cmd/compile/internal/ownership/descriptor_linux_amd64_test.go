// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Run relative to a private directory so descriptor numbers can vary
// independently of the names and contents observed by the child.
func descriptorProgram(t *testing.T, dir string, flags ...string) []byte {
	t.Helper()
	if out, err := build(t, dir, flags...); err != nil {
		t.Fatalf("build %v: %v %s", flags, err, out)
	}
	cmd := testenv.Command(t, filepath.Join(dir, "app"))
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run %v: %v %q", flags, err, out)
	}
	return out
}

func TestDescriptorOffsets(t *testing.T) {
	dir := setup(t)
	write(t, dir, "relay/read.go", `package relay
import "syscall"
func Get(fd int,p []byte,off int64)(int,error){return syscall.Pread(fd,p,off)}
func Put(fd int,p []byte,off int64)(int,error){return syscall.Pwrite(fd,p,off)}
`)
	write(t, dir, "main.go", `package main
import ("syscall";"example.org/check/relay")
func main(){
 root,e:=syscall.Open(".",syscall.O_RDONLY|syscall.O_DIRECTORY,0)
 if e!=nil{return}
 fd,r:=syscall.Openat(root,"record",syscall.O_CREAT|syscall.O_RDWR|syscall.O_TRUNC,0600)
 if r!=nil{return}
 a:=syscall.Close(root)
 if a!=nil{return}
 p:=[]byte{97,98,99,100}
 n,x:=syscall.Write(fd,p)
 if n!=4||x!=nil{return}
 m,y:=relay.Get(fd,p,1)
 if y!=nil||m!=3||string(p[:m])!="bcd"||p[3]!='d'{return}
 j,b:=relay.Put(fd,p,7)
 if b!=nil||j!=4{return}
 k,c:=syscall.Read(fd,p)
 if c!=nil||k!=4||p[0]!=0||p[3]!='b'{return}
 q,f:=relay.Get(fd,p,1<<32+1)
 if f!=nil||q!=0{return}
 h,g:=relay.Get(fd,p,-1)
 if h!=-1||g!=syscall.EINVAL{return}
 u,v:=relay.Put(fd,p[:0],1)
 if u!=0||v!=nil{return}
 z:=syscall.Close(fd)
 if z!=nil{return}
 t,w:=relay.Get(fd,p[:0],0)
 if t!=-1||w!=syscall.EBADF{return}
 again:=syscall.Close(fd)
 if again==syscall.EBADF{println("ok")}
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out := descriptorProgram(t, dir, flags...); string(out) != "ok\n" {
			t.Fatalf("%v: %q", flags, out)
		}
		data, err := os.ReadFile(filepath.Join(dir, "record"))
		if err != nil || string(data) != "abcd\x00\x00\x00bcdd" {
			t.Fatalf("%v: %q, %v", flags, data, err)
		}
	}
}

func TestDescriptorPaths(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func check(path string){
 fd,e:=syscall.Open(path,syscall.O_RDONLY,0)
 if e!=nil {println(fd,e==syscall.EINVAL,e==syscall.ENAMETOOLONG,e.Error());return}
 x:=syscall.Close(fd)
 if x==nil{println("ok")}
}
func main(){
 check("")
 check("go.mod\x00other")
 check("go.mod")
 data:=make([]byte,4097)
 for i:=range data{data[i]='x'}
 check(string(data[:4095]))
 check(string(data[:4096]))
 // Linux can reject flags before inspecting the length of the name.
 fd,e:=syscall.Open(string(data),syscall.O_DIRECTORY|syscall.O_CREAT|syscall.O_WRONLY,0600)
 if e!=nil{println(fd,e==syscall.EINVAL,e.Error())}
 data[4096]=0
 check(string(data))
}`)
	want := descriptorProgram(t, dir)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out := descriptorProgram(t, dir, flags...); !bytes.Equal(out, want) {
			t.Fatalf("%v: %q, want %q", flags, out, want)
		}
	}
}

// Both successful and unsuccessful kernel calls retire the terminated
// path immediately. Conversion errors never lend a path to the kernel.
func TestDescriptorPathLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func main(){
 for range 64{
  fd,e:=syscall.Open("go.mod",syscall.O_RDONLY,0)
  if e!=nil{return}
  c:=syscall.Close(fd)
  if c!=nil{return}
  n,x:=syscall.Open("missing",syscall.O_RDONLY,0)
  if n!=-1||x!=syscall.ENOENT{return}
  a,y:=syscall.Open("go.mod\x00",syscall.O_RDONLY,0)
  if a!=0||y!=syscall.EINVAL{return}
 }
 println("ok")
}`)
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		out := descriptorProgram(t, dir, flags...)
		var retired int
		stats, err := readLedger(bytes.NewReader(out), "ok\n", func(g generation, _ uint64) {
			if g.size != uint64(7+retired%2) {
				t.Fatalf("path %d: size %d", retired, g.size)
			}
			retired++
		})
		if err != nil || retired != 128 || stats.peakObjects != 1 {
			t.Fatalf("%v: %+v, %v", flags, stats, err)
		}
	}
}

func TestDescriptorWorkers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "input", strings.Repeat("abcdefgh", 16))
	write(t, dir, "main.go", `package main
import "syscall"
func read(fd int,out chan<- int,i int){
 p:=make([]byte,8)
 n,e:=syscall.Pread(fd,p,int64(i))
 if e!=nil||n!=8{out<- -1;return}
 out<-int(p[0])
}
func main(){
 fd,e:=syscall.Open("input",syscall.O_RDONLY,0)
 if e!=nil{return}
 done:=make(chan int,64)
 for i:=range 64{go read(fd,done,i)}
 sum:=0
 for range 64{sum+= <-done}
 z:=syscall.Close(fd)
 println(sum,z==nil)
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out := descriptorProgram(t, dir, flags...); string(out) != "6432 true\n" {
			t.Fatalf("%v: %q", flags, out)
		}
	}
}

func TestDescriptorReject(t *testing.T) {
	for name, source := range map[string]string{
		"alias": `func read(p,q []byte){n,e:=syscall.Pread(-1,p,0);if len(q)>0{println(n,e==nil,q[0])}}
func main(){p:=make([]byte,4);read(p,p)}`,
		"status alias": `func update(fd int, p,q *syscall.Stat_t){err:=syscall.Fstat(fd,p);println(err==nil,q.Size)}
func main(){var st syscall.Stat_t;update(0,&st,&st)}`,
		"stale count":               `func main(){p:=make([]byte,4);v:=p[:];n,e:=syscall.Pread(0,v,0);if e==nil{v=v[1:];println(string(v[:n]))}}`,
		"wrong buffer":              `func main(){p:=make([]byte,4);q:=make([]byte,1);n,e:=syscall.Pread(0,p,0);if e==nil{println(string(q[:n]))}}`,
		"descriptor is not a count": `func main(){p:=make([]byte,1);fd,e:=syscall.Open(".",0,0);if e==nil{println(string(p[:fd]))}}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"syscall\"\n"+source)
			rejectProfiles(t, dir)
		})
	}
}

func TestDescriptorTransitions(t *testing.T) {
	const copyPath = "memmove(name, unsafe.Pointer(unsafe.StringData(path)), size-1)"
	const drop = "ownershipFree(name, size)"
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"missing copy", copyPath, "", "unexpected file operation runtime.ownershipWaitFile"},
		{"missing release", drop, "", "unexpected file operation runtime.ownershipFileResult"},
		{"duplicate release", drop, drop + ";" + drop, "unexpected file operation runtime.ownershipFree"},
		{"wrong syscall", "ownershipSysPread(fd, p, offset)", "ownershipSysPwrite(fd, p, offset)", "unexpected file operation runtime.ownershipSysPwrite"},
		{"status operation", "n := ownershipSysFstat(fd, stat)", "n := ownershipSysClose(fd)", "unexpected file operation runtime.ownershipSysClose"},
		{"wrong descriptor", "n := ownershipSysClose(fd)", "n := ownershipSysRead(fd,nil)", "unexpected file operation runtime.ownershipSysRead"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "syscall"
func main(){
 fd,e:=syscall.Open("input",0,0)
 if e!=nil{return}
 var st syscall.Stat_t
 syscall.Fstat(fd,&st)
 p:=make([]byte,1)
 n,x:=syscall.Pread(fd,p,0)
 c:=syscall.Close(fd)
 println(n,x==nil,c==nil)
}`)
			overlay := runtimeSourceOverlay(t, "ownership_file_linux_amd64.go", [2]string{tc.old, tc.replacement})
			if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "ownership: "+tc.want) {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}

func TestDescriptorUnwind(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func check(fd int){
 p:=make([]byte,1)
 n,e:=syscall.Pread(fd,p,0)
 if n==-1&&e==syscall.EBADF{println("closed")}
}
func run(fail bool) {
 defer func(){if recover()!=nil{println("recovered")}}()
 fd,e:=syscall.Open("go.mod",syscall.O_RDONLY,0)
 if e!=nil{return}
 defer check(fd)
 defer syscall.Close(fd)
 fd=-1
 if fail {panic(fd)}
}
func main(){run(false);run(true)}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out := descriptorProgram(t, dir, flags...); string(out) != "closed\nclosed\nrecovered\n" {
			t.Fatalf("%v: %q", flags, out)
		}
	}
}

func TestFileLines(t *testing.T) {
	dir := streamProgram(t, "filelines")
	write(t, dir, "empty", "")
	write(t, dir, "π", strings.Repeat("abc\n", 16384)+"\xff")
	// Reopen the same files to exercise cleanup after read and open errors.
	args := []string{"empty", "π", "missing", "."}
	var want []byte
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		cmd := testenv.Command(t, filepath.Join(dir, "app"), append(args, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(err)
		}
		if flags == nil {
			if !bytes.Contains(out, []byte("16384 65537 π\n")) {
				t.Fatalf("unexpected reference %q", out)
			}
			want = out
		} else if !bytes.Equal(out, want) {
			t.Fatalf("%v: %q, want %q", flags, out, want)
		}
	}
}

// The descriptor boundary also covers invalid paths. Only a caller
// that can bypass the boundary needs a separate poll on the backedge.
func TestDescriptorProgress(t *testing.T) {
	dir := setup(t)
	write(t, dir, "relay/open.go", `package relay
import "syscall"
func Open(path string) (int,error) {return syscall.Open(path,0,0)}`)
	write(t, dir, "main.go", `package main
import "example.org/check/relay"
func work(c <-chan int){println(<-c)}
func main(){
 c:=make(chan int)
 go work(c)
 for {relay.Open("a\x00b")}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		checkLoopPoll(t, dir, false)
	}
	write(t, dir, "relay/open.go", `package relay
import ("syscall";"errors")
func Open(path string)(int,error){
 for i:=range len(path){if path[i]==0{return 0,errors.New("invalid path")}}
 return syscall.Open(path,0,0)
}`)
	checkPolledHelper(t, dir)
}

func TestDescriptorDeclarations(t *testing.T) {
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"status", "func Fstat(fd int, stat *Stat_t) error", "func Fstat(fd int, stat *Stat_t) (int, error)", "invalid file buffer or result type"},
		{"offset", "func Pread(fd int, p []byte, offset int64)", "func Pread(fd int, p []byte, offset uint64)", "invalid file buffer or result type"},
		{"result", "func Close(fd int) error", "func Close(fd int) (int,error)", "invalid file buffer or result type"},
		{"body", "//go:noescape\nfunc Close(fd int) error", "func Close(fd int) error { return nil }", "invalid file operation declaration"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "syscall"
func main(){
 p:=make([]byte,1)
 syscall.Pread(-1,p,0)
 var st syscall.Stat_t
 syscall.Fstat(-1,&st)
 syscall.Close(-1)
}`)
			overlay := packageSourceOverlay(t, "syscall", "ownership_linux_amd64.go", [2]string{tc.old, tc.replacement})
			if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "ownership: "+tc.want) {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}

func TestDescriptorStatus(t *testing.T) {
	dir := setup(t)
	write(t, dir, "input", strings.Repeat("a", 65537))
	write(t, dir, "main.go", `package main
import("errors";"syscall")
func check(fd int,st *syscall.Stat_t)bool{
 err:=syscall.Fstat(fd,st)
 return err==nil && st.Mode&syscall.S_IFMT==syscall.S_IFREG && st.Size==65537 && st.Nlink>0
}
func main(){
 fd,e:=syscall.Open("input",syscall.O_RDONLY,0)
 if e!=nil{return}
 defer syscall.Close(fd)
 var s syscall.Stat_t
 if !check(fd,&s){return}
 err:=syscall.Fstat(-1,&s)
 if !errors.Is(err,syscall.EBADF)||s.Size!=65537{return}
 p:=new(syscall.Stat_t)
 if !check(fd,p)||s.Ino!=p.Ino||p.Mtim.Nsec!=s.Mtim.Nsec{return}
 println("ok")
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out := descriptorProgram(t, dir, flags...); string(out) != "ok\n" {
			t.Fatalf("%v: %q", flags, out)
		}
	}
}

func TestRejectStatLayout(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func main(){var st syscall.Stat_t;syscall.Fstat(-1,&st)}`)
	for _, replacement := range []string{"[2]int64", "[3]*int64", "[24]bool"} {
		overlay := packageSourceOverlay(t, "syscall", "ztypes_linux_amd64.go", [2]string{"X__unused [3]int64", "X__unused " + replacement})
		if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "invalid file status declaration") {
			t.Fatalf("%s: %v %s", replacement, err, out)
		}
	}
}
