// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const readerMethods = `import "io"
type Source int
func (s Source) Read(p []byte)(int,error) {
    if len(p)==0{return 0,io.ErrShortBuffer}
    if s==0{return 0,io.EOF}
    p[0]=byte(s)
    return 1,nil
}
func (s Source) Close()error{
    if s==0{return io.ErrClosedPipe}
    return nil
}
type Other int
func (s Other) Read(p []byte)(int,error){return 0,io.EOF}
func (s Other) Close()error{return io.ErrUnexpectedEOF}
type Cursor struct {N int}
func (s *Cursor) Read(p []byte)(n int,err error){
    if len(p)==0{err=io.ErrShortBuffer;return}
    if s.N==0{err=io.EOF;return}
    p[0]=byte(s.N)
    s.N--
    return 1,nil
}
`

func TestErrorMethod(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"direct", `s:=Source(42);p:=make([]byte,1);n,e:=s.Read(p);if e!=nil||n!=1||p[0]!=42{return}`},
		{"expression", `p:=make([]byte,1);n,e:=Source.Read(Source(0),p);if e!=io.EOF||n!=0||e.Error()!="EOF"{return}`},
		{"single", `s:=Source(0);e:=s.Close();if e!=io.ErrClosedPipe{return}`},
		{"interface", `var s io.Reader=Source(42);p:=make([]byte,1);n,e:=s.Read(p);if e!=nil||n!=1||p[0]!=42{return}`},
		{"short", `var s io.Reader=Source(42);p:=make([]byte,0);n,e:=s.Read(p);if e!=io.ErrShortBuffer||n!=0{return}`},
		{"multi", `var s io.ReadCloser=Source(0);p:=make([]byte,1);n,e:=s.Read(p);if e!=io.EOF||n!=0{return};e=s.Close();if e!=io.ErrClosedPipe{return}`},
		{"discard", `s:=Source(42);p:=make([]byte,1);s.Read(p);if p[0]!=42{return}`},
		{"tagged", `var s io.Reader=Source(42);p:=make([]byte,1);for i:=range 64{if i&1==1{s=Other(i)}else{s=Source(i+1)};n,e:=s.Read(p);if i&1==0{if e!=nil||n!=1||p[0]!=byte(i+1){return}}else if n!=0||e!=io.EOF{return}}`},
		{"implicit zero", `s:=Source(0);var e error;if e!=nil{return};e=s.Close();if e!=io.ErrClosedPipe||e.Error()!=io.ErrClosedPipe.Error(){return}`},
		{"reuse zero", `p:=make([]byte,1);var e error;n,e:=Source(42).Read(p);if e!=nil||n!=1{return};n,e=Source(0).Read(p);if e!=io.EOF||n!=0{return}`},
		{"iteration zero", `for i:=range 9{var e error;if i&1==0{e=io.EOF};if (e==nil)!=(i&1!=0){return}}`},
		{"explicit zero", `var e error=nil;if e!=nil{return};e=io.EOF;if e!=io.EOF||e.Error()!="EOF"{return}`},
		{"sentinel local", `e:=io.EOF;if e!=io.EOF||e.Error()!="EOF"{return};e=nil;if e!=nil{return}`},
		{"tagged close", `var s io.ReadCloser=Source(1);e:=s.Close();if e!=nil{return};s=Other(1);e=s.Close();if e!=io.ErrUnexpectedEOF{return}`},
		{"pointer", `s:=new(Cursor);s.N=1;p:=make([]byte,1);n,e:=s.Read(p);if e!=nil||n!=1||p[0]!=1{return};n,e=s.Read(p);if n!=0||e!=io.EOF{return}`},
		{"pointer interface", `x:=new(Cursor);x.N=1;var s io.Reader=x;p:=make([]byte,1);n,e:=s.Read(p);if e!=nil||n!=1||p[0]!=1{return};n,e=s.Read(p);if n!=0||e!=io.EOF{return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+readerMethods+"func main(){"+tc.body+`;println("pass")}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestErrorMethodImport(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"direct", `s:=leaf.Source(v);return s.Read(p)`},
		{"interface", `var s io.Reader=leaf.Source(v);return s.Read(p)`},
		{"tagged", `var s io.Reader=leaf.Source(v);if v==0{s=leaf.Other(v)};return s.Read(p)`},
		{"initial nil", `var e error;var n int;s:=leaf.Source(v);n,e=s.Read(p);return n,e`},
		{"initial sentinel", `e:=io.EOF;if v==0{return 0,e};s:=leaf.Source(v);return s.Read(p)`},
		{"local binding", `s:=leaf.Source(v);n,e:=s.Read(p);return n,e`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/read.go", "package leaf\n"+readerMethods)
			write(t, dir, "main.go", `package main
import("io";"example.org/check/leaf")
func read(v int,p []byte)(int,error){`+tc.body+`}
func main(){
    p:=make([]byte,1)
    n,e:=read(42,p)
    if n!=1||e!=nil||p[0]!=42{return}
    n,e=read(0,p)
    if n!=0||e!=io.EOF||e.Error()!="EOF"{return}
    println("pass")
}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestRejectErrorMethod(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"method value", `s:=Source(42);f:=s.Read;n,e:=f(p);_=n;_=e`},
		{"method expression", `f:=Source.Read;n,e:=f(Source(42),p);_=n;_=e`},
		{"promoted", `type Outer struct{Source};s:=Outer{42};n,e:=s.Read(p);_=n;_=e`},
		{"unsafe read", `s:=Source(42);_,e:=s.Read(p);println(e.Error())`},
		{"uninitialized", `var e error;println(e.Error())`},
		{"loss of proof", `e:=io.EOF;if e==io.EOF{e=nil;println(e.Error())}`},
		{"zero address", `var e error;q:=&e;*q=io.EOF;println(e.Error())`},
		{"deferred", `s:=Source(42);defer s.Read(p)`},
		{"escaped", `var s io.Reader=Source(1);f:=func(){s.Read(p)};f()`},
		{"changing to pointer", `var s io.Reader=Source(1);x:=new(Cursor);s=x;s.Read(p)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+readerMethods+`
func main(){p:=make([]byte,1);_=p;`+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, args := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, args...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected ownership rejection: %v %s", err, out)
				}
			}
		})
	}
}

func TestStringWriterMethod(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "io"
type sink struct{}
func(sink) WriteString(s string)(int,error){
	if len(s)==0{return 0,io.ErrShortWrite}
	return len(s),nil
}
type full int
func(full) WriteString(s string)(int,error){return 0,io.ErrClosedPipe}
func main(){
	var w io.StringWriter=sink{}
	p:=[]byte{'a','b','c'}
	s:=string(p)
	n,e:=w.WriteString(s)
	if n!=3||e!=nil{return}
	n,e=w.WriteString("")
	if n!=0||e!=io.ErrShortWrite{return}
	w=full(0)
	n,e=w.WriteString(s)
	if n!=0||e!=io.ErrClosedPipe{return}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}
