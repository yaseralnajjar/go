// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// The interface, the enclosing record and a direct call must observe a
// single mutable receiver. Use arbitrary types across a package boundary.
func TestRecordLoan(t *testing.T) {
	dir := setup(t)
	write(t, dir, "stream/stream.go", `package stream
import "io"

type Output struct{ dst io.Writer }
func New(w io.Writer)*Output{return &Output{w}}
func (o *Output) Emit(p []byte)(int,error){return send(o.dst,p)}
func send(w io.Writer,p []byte)(int,error){return w.Write(p)}
`)
	write(t, dir, "main.go", `package main
import("bufio";"io";"example.org/check/stream")
type sink int
func(s sink)Write(p []byte)(int,error){println(int(s),string(p));return len(p),nil}
func main(){
 a:=bufio.NewWriterSize(sink(1),4)
 b:=bufio.NewWriterSize(sink(2),4)
 left:=stream.New(a)
 right:=stream.New(b)
 var alias io.Writer=a
 first:=[]byte("abc")
 next:=[]byte("d")
 x,e:=left.Emit(first)
 y,f:=right.Emit(next)
 z,g:=alias.Write(next)
 println(x,y,z,e==nil,f==nil,g==nil,a.Buffered(),b.Buffered())
 i:=b.Flush()
 j:=a.Flush()
 println(i==nil,j==nil)
}`)
	checkProfiles(t, dir, "3 1 1 true true true 4 1\n2 d\n1 abcd\ntrue true\n")
}

func TestRecordLoanError(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("bufio";"io")
type sink int
func(s sink)Write(p []byte)(int,error){println(len(p));return 0,io.ErrShortWrite}
func forward(w io.Writer,p []byte)(int,error){return w.Write(p)}
func main(){
 w:=bufio.NewWriterSize(sink(1),4)
 data:=[]byte("abcde")
 n,e:=forward(w,data)
 m,f:=forward(w,data)
 println(n,m,e==io.ErrShortWrite,f==io.ErrShortWrite,w.Flush()==io.ErrShortWrite)
}`)
	checkProfiles(t, dir, "5\n0 0 true true true\n")
}

func TestRecordLoanReject(t *testing.T) {
	const start = `package main
import ("bufio";"io")
type sink int
func(s sink)Write(p []byte)(int,error){return len(p),nil}
func send(w io.Writer,p []byte)(int,error){return w.Write(p)}
func main(){
 a:=bufio.NewWriter(sink(1))
 var dst io.Writer=a
 p:=[]byte("a")
 `
	for _, tc := range []struct{ name, body string }{
		{"box reassigned", "dst=bufio.NewWriter(sink(2));send(dst,p)"},
		{"root reassigned", "a=bufio.NewWriter(sink(2));send(dst,p);a.Flush()"},
		{"capture", "go func(){send(dst,p)}();a.Flush()"},
		{"address", "v:=&dst;send(dst,p);*v=sink(2)"},
		{"defer", "defer dst.Write(p);a.Flush()"},
		{"concurrent", "go dst.Write(p);a.Flush()"},
		{"identity", "send(dst,p);println(dst==a)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", start+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

// Output locals must start at zero on each call, and a return that
// exchanges them must finish evaluating before either store commits.
func TestRecordLoanNamedResults(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("bufio";"io")
type sink int
func(s sink) Write(p []byte)(int,error){return len(p),nil}
func send(w io.Writer,p []byte,mode int)(a,b int,err error){
 if mode==0{return}
 a,err=w.Write(p)
 b=mode
 if mode==1{return}
 return b,a,err
}
func main(){
 w:=bufio.NewWriterSize(sink(1),16)
 p:=[]byte("abc")
 for i:=range 3{
  a,b,err:=send(w,p,i)
  println(a,b,err==nil,w.Buffered())
 }
}`)
	checkProfiles(t, dir, "0 0 true 0\n3 1 true 3\n2 3 true 6\n")
}
