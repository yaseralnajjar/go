// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"fmt"
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadFileContents(t *testing.T) {
	dir := setup(t)
	write(t, dir, "empty", "")
	write(t, dir, "π", strings.Repeat("abc\x00\xff", 3277))
	write(t, dir, "relay/read.go", `package relay
import "os"
func Load(path string)([]byte,error){return os.ReadFile(path)}`)
	write(t, dir, "main.go", `package main
import ("example.org/check/relay";"syscall")
func probe(path string,missing,bad bool,size int)bool{
 data,err:=relay.Load(path)
 if (data==nil)!=missing || (err!=nil)!=bad || len(data)!=size{return false}
 for i,b:=range data{if b!="abc\x00\xff"[i%5]{return false}}
 return true
}
func main(){
 for range 16{
  if !probe("empty",false,false,0)||!probe("π",false,false,16385){return}
  if !probe(".",false,true,0)||!probe("missing",true,true,0)||!probe("empty\x00",true,true,0){return}
 }
 // Check descriptor reuse across both successful and failed reads.
 a,e:=syscall.Open("empty",syscall.O_RDONLY,0)
 if e!=nil{return}
 syscall.Close(a)
 if !probe(".",false,true,0)||!probe("π",false,false,16385){return}
 b,f:=syscall.Open("empty",syscall.O_RDONLY,0)
 if f!=nil{return}
 syscall.Close(b)
 if a==b{println("ok")}
}`)
	checkFileReadLedger(t, dir)
}

func checkFileReadLedger(t *testing.T, dir string) {
	t.Helper()
	if out := descriptorProgram(t, dir); string(out) != "ok\n" {
		t.Fatalf("ordinary: %q", out)
	}
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		out := descriptorProgram(t, dir, flags...)
		stats, err := readLedger(bytes.NewReader(out), "ok\n", func(generation, uint64) {})
		if err != nil || stats.acquired == 0 || stats.acquired != stats.released || stats.peakObjects > 5 {
			t.Fatalf("%v: %+v, %v", flags, stats, err)
		}
	}
}

func TestRejectReadFileObservations(t *testing.T) {
	dir := setup(t)
	for _, tc := range []struct{ body, want string }{
		{`if err!=nil{println(err.Error())}`, "projected error"},
		{`_,other:=os.ReadFile(".");println(other==err)`, "both values may be freshly created"},
		{`println(cap(data))`, "cannot observe a capacity"},
		{`type Row struct{Err error};a:=Row{err};b:=Row{os.ErrNotExist};a,b=b,a;if b.Err!=nil{println(b.Err.Error())}`, "projected error"},
		{`type Row struct{Err error};_,other:=os.ReadFile(".");a:=Row{err};b:=Row{other};a,b=b,a;println(a.Err==b.Err)`, "both values may be freshly created"},
	} {
		write(t, dir, "main.go", `package main
import ("os";"io/fs";"errors")
func main(){data,err:=os.ReadFile("missing");_=data;_=err;if errors.Is(fs.ErrNotExist,nil){return};`+tc.body+`}`)
		if out, err := build(t, dir); err != nil {
			t.Fatal(err, out)
		}
		if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, tc.want) {
			t.Fatalf("%s: %v %s", tc.body, err, out)
		}
	}
}

// Each worker owns its file contents across the read loop. Exercise
// successful reads, kernel failures and local conversion errors in the
// same group. The scheduler must be able to run peers on every retry.
func TestReadFileWorkers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "input", strings.Repeat("abcd", 8193))
	write(t, dir, "main.go", `package main
import "os"
func read(done chan<- int, i int){
 name:="input"
 switch i%4{
 case 1:name="missing"
 case 2:name="."
 case 3:name="a\x00b"
 }
 p,err:=os.ReadFile(name)
 if err!=nil{
  if i%4==0||(p==nil)!=(i%4!=2){done<- -1;return}
  done<-0
  return
 }
 if i%4!=0{done<- -1;return}
 sum:=0
 for _,v:=range p{sum+=int(v)}
 done<-sum
}
func main(){
 done:=make(chan int,64)
 for i:=range 64{go read(done,i)}
 sum:=0
 for range 64{sum+= <-done}
 println(sum)
}`)
	want := descriptorProgram(t, dir)
	if string(want) != fmt.Sprintln(16*8193*int('a'+'b'+'c'+'d')) {
		t.Fatalf("ordinary: %q", want)
	}
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if got := descriptorProgram(t, dir, flags...); !bytes.Equal(got, want) {
			t.Fatalf("%v: %q, want %q", flags, got, want)
		}
	}
}

func TestReadFileErrorMatch(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("io/fs";"errors";"syscall";"os")
func main(){
 _,e:=os.ReadFile("missing")
 println(e!=nil,e==fs.ErrNotExist,errors.Is(e,fs.ErrNotExist),errors.Is(e,syscall.ENOENT),errors.Is(e,fs.ErrExist),errors.Is(fs.ErrNotExist,e))
 _,x:=os.ReadFile(".")
 println(x!=nil,errors.Is(x,syscall.EISDIR),errors.Is(x,fs.ErrNotExist))
 _,y:=os.ReadFile("go.mod")
 println(y==nil,errors.Is(y,nil),errors.Is(y,fs.ErrNotExist))
 _,z:=os.ReadFile("go.mod\x00")
 println(z!=nil,errors.Is(z,syscall.EINVAL),errors.Is(z,fs.ErrInvalid))
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out := descriptorProgram(t, dir, flags...); string(out) != "true false true true false false\ntrue true false\ntrue true false\ntrue true false\n" {
			t.Fatalf("%v: %s", flags, out)
		}
	}
}

// The two empty snapshots come from different failures. Rotating
// them with a successful read must preserve both error components,
// their association with the names and the cleanup of the file data.
func TestReadFileRecordTransfer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "input", "hello")
	write(t, dir, "main.go", `package main
import ("errors";"os";"syscall";"io/fs")
type Result struct{Name, Text string; Err error}
func main(){
 for i:=range 41{
  x,e:=os.ReadFile("input")
  y,f:=os.ReadFile("missing")
  z,g:=os.ReadFile(".")
  a:=Result{"input",string(x),e}
  b:=Result{"missing",string(y),f}
  c:=Result{"dir",string(z),g}
  for range i%3{a,b,c=b,c,a}
  switch i%3{
  case 0: if a.Name!="input"||a.Text!="hello"||a.Err!=nil{return}
  case 1: if a.Name!="missing"||a.Text!=""||!errors.Is(a.Err,os.ErrNotExist)||a.Err==fs.ErrNotExist{return}
  case 2: if a.Name!="dir"||a.Text!=""||!errors.Is(a.Err,syscall.EISDIR)||errors.Is(a.Err,os.ErrNotExist){return}
  }
 }
 println("ok")
}`)
	checkFileReadLedger(t, dir)
}

// A pipe reports a size of zero. Reads can stop at arbitrary offsets,
// including near the end of the buffer. Keep growing until a real EOF.
func TestReadFileUnknownSize(t *testing.T) {
	if _, err := os.Stat("/proc/self/fd"); err != nil {
		t.Skip(err)
	}
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "os"
func main(){
 data,err:=os.ReadFile("/proc/self/fd/0")
 if err!=nil||len(data)!=5*65537{return}
 for i,c:=range data{if c!="hello"[i%5]{return}}
 println("ok")
}`)
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{nil, {"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		cmd := testenv.Command(t, filepath.Join(dir, "app"))
		cmd.Stdin = strings.NewReader(strings.Repeat("hello", 65537))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(err)
		}
		if len(flags) == 0 {
			if string(out) != "ok\n" {
				t.Fatalf("ordinary: %q", out)
			}
			continue
		}
		stats, err := readLedger(bytes.NewReader(out), "ok\n", func(generation, uint64) {})
		if err != nil || stats.acquired != stats.released || stats.acquired == 0 {
			t.Fatalf("%v: %+v %v", flags, stats, err)
		}
	}
}
