// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"internal/testenv"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

// Record the read windows as well as the bytes. Landing exactly on
// 15/16 leaves room for one more read from the same backing array.
// Later calls cross both small-object classes and page boundaries.
func TestReadAllWindows(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/reader.go", `package leaf
import "io"
type Reader struct { Calls int; Trace uint64 }
func (r *Reader) Read(p []byte) (int,error) {
 r.Calls++
 r.Trace=r.Trace*65599+uint64(len(p))
 r.Trace=r.Trace*65599+uint64(cap(p))
 if r.Calls==1 {return 0,nil}
 if r.Calls==2 {
  n:=480
  if n<0||n>len(p){return 0,io.ErrShortBuffer}
  return n,nil
 }
 if r.Calls==3 && len(p)>0 {p[0]=11;return 1,nil}
 for i:=range p{p[i]=byte(r.Calls)}
 if r.Calls==22{return len(p),io.ErrClosedPipe}
 return len(p),nil
}
func Collect(r io.Reader)([]byte,error){return io.ReadAll(r)}
`)
	write(t, dir, "main.go", `package main
import ("io";"example.org/check/leaf")
func main(){
 r:=new(leaf.Reader)
 b,e:=leaf.Collect(r)
 if e!=io.ErrClosedPipe||r.Calls!=22||len(b)<1000000{return}
 var sum int
 for _,x:=range b{sum+=int(x)}
 println("pass",r.Trace,len(b),sum)
}`)
	if out, err := build(t, dir); err != nil {
		t.Fatalf("ordinary build: %v %s", err, out)
	}
	out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
	if err != nil || !strings.HasPrefix(string(out), "pass ") {
		t.Fatalf("ordinary run: %v %q", err, out)
	}
	checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
		stats, err := readLedger(pipe, string(out), func(generation, uint64) {})
		if err == nil && (stats.acquired == 0 || stats.acquired != stats.released || stats.peakObjects > 5) {
			t.Errorf("scratch lifetimes: %+v", stats)
		}
		return err
	})
}

func TestReadAllLoans(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("bytes";"strings";"io")
type last int
func(last) Read(p []byte)(int,error){return copy(p,"end"),io.EOF}
func main(){
 src:=make([]byte,8193)
 for i:=range src {src[i]=byte(i)}
 r:=bytes.NewReader(src)
 a,e:=io.ReadAll(r)
 empty,f:=io.ReadAll(r)
 if e!=nil||f!=nil||empty==nil||len(empty)!=0||len(a)!=len(src){return}
 clear(src)
 for i,x:=range a {if x!=byte(i){return}}
 text:=strings.NewReader("word")
 b,g:=io.ReadAll(text)
 c,h:=io.ReadAll(last(0))
 if g==nil&&h==nil&&string(b)=="word"&&string(c)=="end"{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestReadAllReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"negative", "return -1,nil"},
		{"excess", "return len(p)+1,nil"},
		{"missing lower", "n:=int(r);if n<=len(p){return n,nil};return 0,nil"},
		{"partial guard", "n:=int(r);if n<0{return 0,nil};if n%2==0&&n>len(p){return 0,nil};return n,nil"},
		{"different paths", "n:=int(r);if n>=0||n<=len(p){return n,nil};return 0,nil"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "io"
type stream int
func(r stream)Read(p []byte)(int,error){`+tc.body+`}
func main(){b,e:=io.ReadAll(stream(5));println(len(b),e==nil)}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestReplaceCommand(t *testing.T) {
	dir := streamProgram(t, "replace")
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, tc := range []struct{ input, old, next string }{
			{"", "", "."},
			{"a\xffé\x00🙂", "", "+"},
			{"aaaaaa", "aa", ""},
			{strings.Repeat("a", 511) + strings.Repeat("δxyz\x00", 50000), "δxyz", "a longer string"},
		} {
			cmd := testenv.Command(t, filepath.Join(dir, "app"), tc.old, tc.next)
			cmd.Stdin = strings.NewReader(tc.input)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			got, err := cmd.Output()
			want := bytes.ReplaceAll([]byte(tc.input), []byte(tc.old), []byte(tc.next))
			if err != nil || !bytes.Equal(got, want) || stderr.Len() != 0 {
				t.Fatalf("%v replacing %q in %d bytes: got %d bytes, want %d, %v %s", flags, tc.old, len(tc.input), len(got), len(want), err, stderr.Bytes())
			}
		}
	}
}

// The result changes hands twice. Each reader keeps its own input
// live until the last call through that reader, including across Reset.
func TestReturnedBufferReaders(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/input.go", `package leaf
import "io"
func Generate(n int)[]byte{
 var b []byte
 for i:=range n{b=append(b,byte(i))}
 return b
}
func Collect(r io.Reader)([]byte,error){return io.ReadAll(r)}
`)
	write(t, dir, "main.go", `package main
import ("bytes";"example.org/check/leaf")
func test(n int)bool{
 a:=leaf.Generate(n)
 r:=bytes.NewReader(a)
 b,e:=leaf.Collect(r)
 if e!=nil||len(b)!=n||r.Len()!=0{return false}
 clear(a)
 r.Reset(b)
 if r.Size()!=int64(n){return false}
 c,f:=leaf.Collect(r)
 clear(b)
 if f!=nil||len(c)!=n||c==nil{return false}
 for i,v:=range c{if v!=byte(i){return false}}
 return true
}
func main(){
 for range 3{
   if !test(0)||!test(1)||!test(8193)||!test(131073){return}
 }
 println("pass")
}`)
	checkLedgerProfiles(t, dir, func(input io.Reader) error {
		stats, err := readLedger(input, "pass\n", func(generation, uint64) {})
		if err == nil && (stats.acquired == 0 || stats.acquired != stats.released || stats.peakObjects > 7) {
			t.Errorf("reader lifetimes: %+v", stats)
		}
		return err
	})
}

func TestReceiverCapacity(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/reader.go", `package leaf
import "io"
type Reader struct { src []byte }
func New(p []byte)*Reader{return &Reader{src:p}}
func(r *Reader) Capacity()int{b:=r.src;return cap(b)}
func(r *Reader) SizeWith(p []byte)(int,error){b:=r.src;return len(b)+cap(p),io.EOF}
func(r *Reader) Read(p []byte)(int,error){
 b:=r.src
 if cap(b)>len(b){return 0,io.ErrClosedPipe}
 return 0,io.EOF
}
func Produce(n int)[]byte{
 var b []byte
 for range n {b=append(b,1)}
 return b
}
`)
	const prefix = `package main
import ("io";"example.org/check/leaf")
func main(){
 a:=leaf.Produce(5)
 b:=make([]byte,2,10)
 s:=leaf.New(b)
 `
	write(t, dir, "main.go", prefix+`r:=leaf.New(a);dst:=make([]byte,1,10);n,e:=r.SizeWith(dst);println(n,e==io.EOF,s.Capacity())}`)
	checkProfiles(t, dir, "15 true 10\n")
	for _, tc := range []struct{ name, body string }{
		{"receiver", `r:=leaf.New(a);println(r.Capacity(),s.Capacity(),io.EOF!=nil)`},
		{"explicit argument", `n,e:=s.SizeWith(a);println(n,e==io.EOF)`},
		{"forwarded receiver", `r:=leaf.New(a);v,e:=io.ReadAll(r);println(len(v),e==nil,s.Capacity())`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", prefix+tc.body+"}")
			rejectProfilesWith(t, dir, "cannot observe a capacity")
		})
	}
}

// A descriptor call inside an imported method must yield to other
// goroutines while the reader, its scratch space and its result are live.
// Do not supply input until a timer has fired on the same scheduler.
func TestReadAllWorker(t *testing.T) {
	dir := setup(t)
	const leaf = `package leaf
import ("io";"syscall")
type Source int
func (s Source) Read(p []byte)(int,error){
	n,e:=syscall.Read(int(s),p)
	if e!=nil{return 0,e}
	if n==0{return 0,io.EOF}
	return n,nil
}`
	write(t, dir, "leaf/source.go", leaf)
	write(t, dir, "main.go", `package main
import ("example.org/check/leaf";"io";"time";"syscall")
func read(done chan int){
	b,e:=io.ReadAll(leaf.Source(syscall.Stdin))
	if e!=nil||len(b)!=1{done<- -1;return}
	done<-int(b[0])
}
func main(){
	done:=make(chan int)
	go read(done)
	time.Sleep(2*time.Millisecond)
	println("ready")
	println(<-done)
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		out, tail := inputAfter(t, "ready\n", 42, filepath.Join(dir, "app"))
		if out != "" || tail != "42\n" {
			t.Fatalf("%v: stdout %q stderr %q", flags, out, tail)
		}
	}
	// The syscall is now conditional. The caller needs an actual poll
	// on its zero-progress backedge, even with both buffers live.
	write(t, dir, "leaf/source.go", strings.Replace(leaf, "n,e:=", "if s<0{return 0,nil};n,e:=", 1))
	const spin = `package main
import ("example.org/check/leaf";"io";"time")
func report(){println("unexpected defer")}
func collect()([]byte,error){return io.ReadAll(leaf.Source(-1))}
func work(c chan int){
    defer report()
    c<-1
    b,e:=collect()
    println("resumed",len(b),e==nil)
}
func main(){
    c:=make(chan int)
    go work(c)
    <-c
    time.Sleep(5*time.Millisecond)
    println("stopped")
}`
	write(t, dir, "main.go", spin)
	checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
		stats, err := readLedger(pipe, "stopped\n", func(generation, uint64) {})
		if err == nil && (stats.peakObjects < 2 || stats.acquired != stats.released) {
			t.Errorf("live read buffers during shutdown: %+v", stats)
		}
		return err
	})
	// An exported entry cannot propagate a private shutdown bit.
	// The unscheduled path must still fail the linker's progress check.
	write(t, dir, "main.go", strings.ReplaceAll(spin, "collect()", "Collect()"))
	rejectProfilesWith(t, dir, "potentially unbounded function")
}

func TestReadAllNonempty(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "io"
type reader int
func(reader)Read(p []byte)(int,error){return 1,io.EOF}
func main(){b,e:=io.ReadAll(reader(0));println(len(b),e==nil)}`)
	checkProfiles(t, dir, "1 true\n")
}

func TestReadSuffixBounds(t *testing.T) {
	const size = "size:=min(max(n,1),256)"
	const stop = "if used==len(buf){break}"
	for _, tc := range []struct {
		name, decl, before, after string
		safe                      bool
	}{
		{"guarded", size, "", stop, true},
		{"zero size", "size:=min(max(n,0),256)", "", stop, false},
		{"stale size", size + ";size=0", "", stop, false},
		{"shortened", size, "buf=buf[:0]", stop, false},
		{"empty suffix", size, "used=len(buf)", stop, false},
		{"other header", size, "used=len(q)", stop, false},
		{"backedge", size, "", "if used>len(buf){break}", false},
		{"bypass", size, "", "if n>0&&used==len(buf){break}", false},
		{"reset", size, "", stop + ";used=len(buf)", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "io"
type reader int
func(reader)Read(p []byte)(int,error){return 1,io.EOF}
func read(n int,q []byte)int{
	`+tc.decl+`
	var chunk []byte
	chunk=append(chunk,make([]byte,size)...)
	buf:=chunk[:cap(chunk)]
	used:=0
	for {
		`+tc.before+`
		m,e:=reader(0).Read(buf[used:])
		used+=m
		if e!=nil{return len(buf[:used])}
		`+tc.after+`
	}
	return 0
}
func main(){q:=make([]byte,1024);println(read(0,q))}`)
			if tc.safe {
				checkProfiles(t, dir, "1\n")
			} else {
				rejectProfiles(t, dir)
			}
		})
	}
}
