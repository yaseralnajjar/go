// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"testing"
)

func writeFiniteStream(t *testing.T, dir string) {
	t.Helper()
	write(t, dir, "relay/relay.go", `package relay
import "io"
func Transfer(w io.Writer,r io.Reader,b []byte)(int64,error){return transfer(w,r,b)}
func transfer(w io.Writer,r io.Reader,b []byte)(int64,error){return io.CopyBuffer(w,r,b)}
`)
	write(t, dir, "stream/stream.go", `package stream
import "io"
type Input struct{Left int}
type Output struct{Bytes int}
func (r *Input) Read(b []byte)(int,error){
 if r.Left==0{return 0,io.EOF}
 r.Left--
 return copy(b,"abcdefghijklmnopqrstuvwxyz"),nil
}
func (w *Output) Write(b []byte)(int,error){
 if len(b)!=26 || b[25]!='z'{return 0,io.ErrShortWrite}
 w.Bytes+=len(b)
 return len(b),nil
}
`)
	write(t, dir, "main.go", `package main
import ("example.org/check/relay";"example.org/check/stream")
func worker(out chan int, n int){
 var src stream.Input
 var dst stream.Output
 src.Left=n
 b:=make([]byte,128)
 size,err:=relay.Transfer(&dst,&src,b)
 v:=0
 if err==nil && size==int64(n*26) && src.Left==0 && b[0]=='a'{v=dst.Bytes}
 out<-v
}
func main(){
 a:=make(chan int)
 b:=make(chan int,1)
 go worker(a,4096)
 go worker(b,8192)
 x:=<-a
 y:=<-b
 if x==4096*26 && y==8192*26{println("pass")}
}
`)
}

func TestFiniteStreamWorkers(t *testing.T) {
	dir := setup(t)
	writeFiniteStream(t, dir)
	checkProfiles(t, dir, "pass\n")
}

// These readers may return an in-range count forever. Reject them
// before execution even when the caller ignores the copied data.
func TestUnboundedStreamWorkers(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"empty", "return 0,nil"},
		{"positive", "return len(b),nil"},
		{"test only", "if r.N==0{return 0,io.EOF};return 1,nil"},
		{"wrong field", "if r.N==0{return 0,io.EOF};r.M--;return 1,nil"},
		{"step two", "if r.N==0{return 0,io.EOF};r.N-=2;return 1,nil"},
		{"wrong direction", "if r.N<=0{return 0,io.EOF};r.N++;return 1,nil"},
		{"reset", "if r.N==0{return 0,io.EOF};r.N=3;return 1,nil"},
		{"missing error", "if r.N==0{return 0,nil};r.N--;return 1,nil"},
		{"different bound", "if r.N==r.M{return 0,io.EOF};r.M--;return 1,nil"},
		{"deferred reset", "defer func(){r.N=3}();if r.N==0{return 0,io.EOF};r.N--;return 1,nil"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "io"
type source struct{N,M int}
type sink int
func(r *source)Read(b []byte)(int,error){`+tc.body+`}
func(sink)Write(b []byte)(int,error){return len(b),nil}
func work(out chan int){var r source;r.N=3;b:=make([]byte,2);n,e:=io.CopyBuffer(sink(1),&r,b);if e!=nil{n=0};out<-int(n)}
func main(){c:=make(chan int);go work(c);println(<-c)}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestStreamBackedge(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		progress   string
	}{
		{"terminal", "if err!=nil{return n}", "finite"},
		{"ignored", "if err!=nil{n++}", "poll"},
		{"cleared", "err=nil;if err!=nil{return n}", "poll"},
		{"opposite", "if err==nil{return n}", "poll"},
		{"bypass", "if n==1{continue};if err!=nil{return n}", "poll"},
		{"hidden alias", "x:=r;_,_=x.Read(p);if err!=nil{return n}", "reject"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "io"
type source int
func(source)Read(b []byte)(int,error){return 1,io.EOF}
func drain(r io.Reader,p []byte)int{for{n,err:=r.Read(p);`+tc.body+`}}
func work(out chan int){b:=make([]byte,3);n:=drain(source(1),b);out<-n}
func main(){c:=make(chan int);go work(c);println(<-c)}`)
			switch tc.progress {
			case "finite":
				checkProfiles(t, dir, "1\n")
				checkLoopPoll(t, dir, false)
			case "poll":
				// An error test that misses a backedge cannot prove
				// termination. The worker needs a cancellation point.
				checkPolledHelper(t, dir)
			case "reject":
				rejectProfiles(t, dir)
			}
		})
	}
}

// A reader that always fills part of the request suffices for ReadFull,
// even when the very same reader cannot terminate io.Copy. A reader
// that sometimes returns no data must instead prove a finite lifetime.
func TestFillWorkers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "source/source.go", `package source
import "io"
type Repeat int
func(Repeat)Read(b []byte)(int,error){return copy(b,"xy"),nil}
type Partial struct{Left int}
func(r *Partial)Read(b []byte)(int,error){
 if r.Left==0{return 0,io.EOF}
 r.Left--
 return copy(b,"p"),nil
}
type Stall struct{Left int}
func(s *Stall)Read(b []byte)(int,error){
 if s.Left<=0{return 0,io.EOF}
 s.Left--
 return 0,nil
}
type End int
func(End)Read(b []byte)(int,error){return 0,io.EOF}
`)
	write(t, dir, "relay/relay.go", `package relay
import "io"
func Fill(r io.Reader,b []byte)(int,error){return io.ReadFull(r,b)}
func Minimum(r io.Reader,b []byte,n int)(int,error){return io.ReadAtLeast(r,b,n)}
`)
	write(t, dir, "main.go", `package main
import ("io";"example.org/check/source";"example.org/check/relay")
func read(c chan int,m int) {
 b:=make([]byte, 5)
 good:=0
 n,err:=relay.Fill(source.Repeat(1),b)
 if n==5 && err==nil && b[3]=='y' && b[4]=='x'{good++}
 n,err=relay.Minimum(source.Repeat(1),b,m)
 if n==4 && err==nil {good++}
 var p source.Partial
 p.Left=3
 n,err=relay.Fill(&p,b)
 if n==3 && err==io.ErrUnexpectedEOF && b[2]=='p' && p.Left==0{good++}
 var s source.Stall
 s.Left=8
 n,err=relay.Fill(&s,b)
 if n==0 && err==io.EOF && s.Left==0 {good++}
 n,err=relay.Fill(source.End(1),b)
 if n==0 && err==io.EOF{good++}
 n,err=relay.Minimum(source.Repeat(1),b,m+4)
 if n==0 && err==io.ErrShortBuffer{good++}
 n,err=relay.Minimum(source.Repeat(1),b,-m)
 if n==0 && err==nil{good++}
 n,err=relay.Fill(source.Repeat(1),b[:0])
 if n==0 && err==nil{good++}
 c<-good
}
func main(){
 a:=make(chan int)
 b:=make(chan int,1)
 go read(a,3)
 go read(b,4)
 x:=<-a
 y:=<-b
 if x==8 && y==8{println("pass")}
}
`)
	checkProfiles(t, dir, "pass\n")
}

func TestFillProgressReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"no progress", "return 0,nil"},
		{"empty copy", `return copy(b,""),nil`},
		{"one stalled branch", "if r.N!=0{return 1,nil};return 0,nil"},
		{"reset", "if r.N==0{return 0,io.EOF};r.N=1;return 0,nil"},
		{"miss zero", "if r.N==0{return 0,io.EOF};r.N-=2;return 0,nil"},
		{"changed header", `b=b[:0];return copy(b,"x"),nil`},
		{"wrong buffer", "var a [0]byte;return copy(a[:],b),nil"},
		{"invalid count", "return len(b)+1,nil"},
		{"deferred change", "defer func(){n=0}();return 1,nil"},
		{"end is empty", `s:="x";i:=r.N;if i<0||i>len(s){return 0,io.EOF};k:=copy(b,s[i:]);return k,nil`},
		{"other string", `s:="x";t:="xx";i:=r.N;if i<0||i>=len(t){return 0,io.EOF};k:=copy(b,s[i:]);return k,nil`},
		{"wrong index", `s:="x";i:=r.N;j:=0;if j>=len(s){return 0,io.EOF};k:=copy(b,s[i:]);return k,nil`},
		{"changed index", `s:="x";i:=0;if i>=len(s){return 0,io.EOF};i=r.N;k:=copy(b,s[i:]);return k,nil`},
		{"truncated", `s:="xx";i:=r.N;if i<0||i>=len(s){return 0,io.EOF};s=s[:1];k:=copy(b,s[i:]);return k,nil`},
		{"empty window", `s:="xx";i:=r.N;if i<0||i>=len(s){return 0,io.EOF};k:=copy(b,s[i:i]);return k,nil`},
		{"conditional guard", `s:="x";i:=r.N;if i>=len(s)&&i!=1{return 0,io.EOF};k:=copy(b,s[i:]);return k,nil`},
		{"no return", `s:="x";i:=r.N;if i>=len(s){r.N=0};k:=copy(b,s[i:]);return k,nil`},
		{"result changed", `s:="xx";i:=r.N;if i<0||i>=len(s){return 0,io.EOF};k:=copy(b,s[i:]);k=0;return k,nil`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "io"
type input struct{N int}
func(r *input)Read(b []byte)(n int,e error){`+tc.body+`}
func read(c chan int){
 var r input
 r.N=1
 b:=make([]byte,3)
 n,e:=io.ReadFull(&r,b)
 if e!=nil{n=0}
 c<-n
}
func main(){c:=make(chan int);go read(c);println(<-c)}
`)
			rejectProfiles(t, dir)
		})
	}
}

// The reader and relay are compiled independently. A worker can use
// the bytes delivered alongside EOF without reading any spare capacity.
func writeCountWorkers(t *testing.T, dir string) {
	t.Helper()
	write(t, dir, "source/source.go", `package source
import "io"
type Text int
func(Text)Read(p []byte)(int,error){return copy(p,"xyz"),io.EOF}
`)
	write(t, dir, "relay/read.go", `package relay
import "io"
func Read(r io.Reader,p []byte)([]byte,error){
	n,e:=r.Read(p)
	k:=n
	return p[:k],e
}`)
	write(t, dir, "main.go", `package main
import ("io";"example.org/check/source";"example.org/check/relay")
func consume(p []byte)int {
	data,err:=relay.Read(source.Text(0),p)
	if err!=io.EOF{return -1}
	sum:=0
	for _,b:=range data{sum+=int(b)}
	return sum
}
func worker(out chan int){
	p:=make([]byte,131073)
	sum:=consume(p)+consume(p[:1])+consume(p[:0])
	out<-sum
}
func main(){
	a:=make(chan int,1)
	b:=make(chan int,1)
	go worker(a)
	go worker(b)
	x:=<-a
	y:=<-b
	if x==483 && y==x{println("ok")}
}`)
}

func TestCountWorkers(t *testing.T) {
	dir := setup(t)
	writeCountWorkers(t, dir)
	checkProfiles(t, dir, "ok\n")
}
