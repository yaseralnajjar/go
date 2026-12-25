// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"internal/testenv"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A nonblocking socket must preserve EAGAIN across a duplicated
// descriptor. A truncated receive may report more than it copied.
func TestDatagramControls(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func main(){
 p,err:=syscall.Socketpair(syscall.AF_UNIX,syscall.SOCK_DGRAM,0)
 if err!=nil{return}
 defer syscall.Close(p[0])
 defer syscall.Close(p[1])
 dup,err:=syscall.Dup(p[1])
 if err!=nil{return}
 defer syscall.Close(dup)
 syscall.CloseOnExec(dup)
 if syscall.SetNonblock(dup,true)!=nil||syscall.SetNonblock(p[1],true)!=nil{return}
 data:=make([]byte,3)
 n,a,e:=syscall.Recvfrom(p[1],data,0)
 println(n,a==nil,e==syscall.EAGAIN)
 if syscall.SetNonblock(dup,false)!=nil{return}
 if _,err:=syscall.Write(p[0],[]byte("abcdefg"));err!=nil{return}
 j,s,m:=syscall.Recvfrom(p[1],data,syscall.MSG_PEEK)
 println(j,s==nil,m==nil,string(data))
 k,b,x:=syscall.Recvfrom(p[1],data,syscall.MSG_TRUNC)
 println(k,b==nil,x==nil,string(data))
 if _,err:=syscall.Write(p[0],[]byte(""));err!=nil{return}
 l,f,y:=syscall.Recvfrom(p[1],data[:0],0)
 println(l,f==nil,y==nil)
 q,h,z:=syscall.Recvfrom(-1,data,0)
 println(q,h==nil,z==syscall.EBADF,syscall.SetNonblock(-1,true)==syscall.EBADF)
}`)
	checkProfiles(t, dir, "-1 true true\n3 true true abc\n7 true true abc\n0 true true\n-1 true true true\n")
}

func TestDatagramContract(t *testing.T) {
	for _, tc := range []struct{ name, pkg, file, from, to, want string }{
		{"pointer command", "syscall", "ownership_linux_amd64.go", "fcntl(fd, F_GETFL, 0)", "fcntl(fd, F_GETLK, 0)", "syscall.fcntl requires argument 2"},
		{"dynamic command", "syscall", "ownership_linux_amd64.go", "fcntl(fd, F_GETFL, 0)", "fcntl(fd, fd, 0)", "syscall.fcntl requires argument 2"},
		{"address size", "runtime", "ownership_socket_linux_amd64.s", "MOVL $112, (R9)", "MOVL $113, (R9)", "runtime.ownershipSysRecvfrom"},
		{"capacity", "runtime", "ownership_socket_linux_amd64.s", "MOVL $45, AX // recvfrom", "MOVQ DI, DX\n\tMOVL $45, AX // recvfrom", "runtime.ownershipSysRecvfrom"},
		{"address check", "runtime", "ownership_socket_linux_amd64.go", "ownershipSocketAddress(n, &addr)\n\treturn count", "return count", "runtime.ownershipSocketAddress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "syscall"
func main(){
 syscall.SetNonblock(0,true)
 b:=make([]byte,1)
 _,_,_=syscall.Recvfrom(0,b,0)
}`)
			overlay := packageSourceOverlay(t, tc.pkg, tc.file, [2]string{tc.from, tc.to})
			if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, tc.want) {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}

func TestDatagramCollector(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("testdata", "udpcollect", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, profile := range []struct {
		name  string
		flags []string
	}{
		{"ordinary", nil},
		{"ownership", []string{"-ownership"}},
		{"debug", []string{"-ownership", "-gcflags=all=-N -l"}},
	} {
		t.Run(profile.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", string(src))
			if out, err := build(t, dir, profile.flags...); err != nil {
				t.Fatalf("build: %v %s", err, out)
			}
			for _, procs := range []int{1, 4} {
				t.Run(strconv.Itoa(procs), func(t *testing.T) {
					checkCollector(t, filepath.Join(dir, "app"), procs)
				})
			}
		})
	}
}

func checkCollector(t *testing.T, app string, procs int) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := testenv.CommandContext(t, ctx, app)
	cmd.Env = append(cmd.Environ(), fmt.Sprintf("GOMAXPROCS=%d", procs))
	stop, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	control, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	log := bufio.NewReader(control)
	var port int
	if _, err := fmt.Fscanln(log, &port); err != nil || port < 1 || port > 65535 {
		t.Fatalf("port %d: %v", port, err)
	}
	dst := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}
	dec := json.NewDecoder(output)
	type receipt struct {
		Port, Bytes      int
		Truncated, Valid bool
	}
	var count int
	for range 3 {
		conn, err := net.DialUDP("udp4", nil, dst)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		for _, data := range [][]byte{nil, []byte("false"), []byte("{"), []byte("[[null]]"), append([]byte("0"), bytes.Repeat([]byte(" "), 4095)...), append([]byte("1"), bytes.Repeat([]byte(" "), 4096)...)} {
			if n, err := conn.Write(data); err != nil || n != len(data) {
				t.Fatalf("sent %d: %v", n, err)
			}
			var got receipt
			if err := dec.Decode(&got); err != nil {
				t.Fatal(err)
			}
			want := receipt{conn.LocalAddr().(*net.UDPAddr).Port, len(data), len(data) > 4096, len(data) <= 4096 && json.Valid(data)}
			if got != want {
				t.Fatalf("receipt %+v, want %+v", got, want)
			}
			count++
		}
	}
	if err := stop.Close(); err != nil {
		t.Fatal(err)
	}
	var total int
	if _, err := fmt.Fscanln(log, &total); err != nil || total != count {
		t.Fatalf("total %d, want %d: %v", total, count, err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}

// The receiver borrows only the middle of a live buffer. MSG_TRUNC
// reports the original length. Neither the untouched suffix nor the
// sender's immutable snapshot may be lost at the scheduling boundary.
func TestDatagramLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func emit(fd int,text string)int {
 msg:=text+text
 for range 128 {
  n,err:=syscall.Write(fd,[]byte(msg))
  if err!=nil||n!=len(msg){return -1}
 }
 return 128
}
func writer(fd int,done chan int){
 n:=emit(fd,"abcdefghijklmnopqrstuvwxyz012345")
 syscall.Close(fd)
 done<-n
}
func main(){
 pair,err:=syscall.Socketpair(syscall.AF_UNIX,syscall.SOCK_DGRAM,0)
 if err!=nil{return}
 buf:=make([]byte,4101)
 buf[0]=1
 buf[64]=2
 done:=make(chan int)
 go writer(pair[0],done)
 for range 128 {
  n,a,err:=syscall.Recvfrom(pair[1],buf[1:64],syscall.MSG_TRUNC)
  if err!=nil||a!=nil||n!=64||buf[0]!=1||buf[1]!='a'||buf[63]!='4'||buf[64]!=2{return}
 }
 syscall.Close(pair[1])
 if <-done==128{println("ok")}
}`)
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		stats, err := readLedger(r, "ok\n", func(generation, uint64) {})
		t.Logf("datagrams %+v", stats)
		// The receive buffer stays on the stack. Only the snapshot needs storage.
		if err == nil && (stats.acquired != 1 || stats.peakBytes != 64) {
			return fmt.Errorf("unexpected datagram storage %+v", stats)
		}
		return err
	})
}

func TestDatagramReadOnlyReject(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func main(){
 s:="abc"
 _,_,_=syscall.Recvfrom(0,[]byte(s),0)
 println(s)
}`)
	rejectProfiles(t, dir)
}
