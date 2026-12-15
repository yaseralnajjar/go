// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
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
		valid      bool
	}{
		{"terminal", "if err!=nil{return n}", true},
		{"ignored", "if err!=nil{n++}", false},
		{"cleared", "err=nil;if err!=nil{return n}", false},
		{"opposite", "if err==nil{return n}", false},
		{"bypass", "if n==1{continue};if err!=nil{return n}", false},
		{"hidden alias", "x:=r;_,_=x.Read(p);if err!=nil{return n}", false},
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
			if tc.valid {
				checkProfiles(t, dir, "1\n")
				return
			}
			if out, err := build(t, dir); err != nil {
				t.Fatalf("baseline %v: %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("invalid progress proof %v: %s", err, out)
			}
		})
	}
}
