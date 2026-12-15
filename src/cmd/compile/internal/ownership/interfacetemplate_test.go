// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestImportedInterfaceParameters(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"call", "func Read(r io.Reader,p []byte)(int,error){return r.Read(p)}", "r:=new(Cursor);r.N=42;n,e:=leaf.Read(r,b);if e!=nil||n!=1||r.N!=41||b[0]!=42{return}"},
		{"local", "func Read(r io.Reader,p []byte)(int,error){return r.Read(p)}", "var r io.Reader=Source(42);n,e:=leaf.Read(r,b);if e!=nil||n!=1||b[0]!=42{return}"},
		{"chain", "func Read(r io.Reader,p []byte)(int,error){return Step(p,r)};func Step(p []byte,r io.Reader)(int,error){return r.Read(p)}", "n,e:=leaf.Read(Source(0),b);if n!=0||e!=io.EOF{return}"},
		{"library", "func Read(r io.Reader,p []byte)(int,error){return io.ReadFull(r,p)}", "r:=new(Cursor);r.N=1;n,e:=leaf.Read(r,b);if n!=1||e!=io.ErrUnexpectedEOF||b[0]!=1{return}"},
		{"custom", "type Value interface{Get()int};func Read(x Value,s []byte)int{return x.Get()+len(s)};var _ io.Reader", "if leaf.Read(V(39),b)!=42{return}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", "package leaf\nimport \"io\"\n"+tc.decl)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\n"+readerMethods+"\ntype V int;func(v V)Get()int{return int(v)}\nfunc main(){b:=make([]byte,3);"+tc.body+`;println("ok")}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRejectImportedInterfaceParameters(t *testing.T) {
	const read = "func Read(r io.Reader,p []byte)(int,error){return r.Read(p)}"
	for _, tc := range []struct{ name, decl, body string }{
		{"indirect", read, `f:=leaf.Read;f(Source(1),b)`},
		{"moved", read, `c:=make(chan *Cursor,1);r:=new(Cursor);c<-r;leaf.Read(r,b)`},
		{"alias", read, `r:=new(Cursor);x:=&r.N;leaf.Read(r,b);_=*x`},
		{"assert", `func Read(r io.Reader,p []byte)(int,error){return r.(io.ReadCloser).Read(p)}`, `leaf.Read(Source(1),b)`},
		{"escape", `var saved io.Reader;func Read(r io.Reader,p []byte)(int,error){saved=r;return r.Read(p)}`, `leaf.Read(Source(1),b)`},
		{"rebind", `func Read(r io.Reader,p []byte)(int,error){r=nil;return r.Read(p)}`, `leaf.Read(Source(1),b)`},
		{"recursion", `func Read(r io.Reader,p []byte)(int,error){return Read(r,p)}`, `leaf.Read(Source(1),b)`},
		{"nil", read, `leaf.Read(nil,b)`},
		{"unused receiver", `func Read(r io.Reader,p []byte)(int,error){return 0,nil}`, `r:=new(Cursor);c:=make(chan *Cursor,1);c<-r;leaf.Read(r,b)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", "package leaf\nimport \"io\"\n"+tc.decl)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\n"+readerMethods+"\nfunc main(){b:=make([]byte,3);"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestReadAtLeast(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"empty", "", `n,e:=io.ReadFull(r,b[:0]);if n!=0||e!=nil||r.N!=2{return}`},
		{"negative", "", `n,e:=io.ReadAtLeast(r,b,-1);if n!=0||e!=nil||r.N!=2{return}`},
		{"short", "", `n,e:=io.ReadAtLeast(r,b,4);if n!=0||e!=io.ErrShortBuffer||r.N!=2{return}`},
		{"max", "", `n,e:=io.ReadAtLeast(r,b,1<<63-1);if n!=0||e!=io.ErrShortBuffer||r.N!=2{return}`},
		{"partial", "", `n,e:=io.ReadFull(r,b);if n!=2||e!=io.ErrUnexpectedEOF||b[0]!=2||b[1]!=1||b[2]!=0{return}`},
		{"exact", "", `n,e:=io.ReadAtLeast(r,b,2);if n!=2||e!=nil||r.N!=0{return};n,e=io.ReadFull(r,b);if n!=0||e!=io.EOF{return}`},
		{"delegated", `func fill(r io.Reader,p []byte)(int,error){return io.ReadFull(r,p)}`, `var x io.Reader=r;n,e:=fill(x,b[:2]);if n!=2||e!=nil||b[0]!=2||b[1]!=1{return}`},
		{"data with EOF", `type T int;func(T)Read(b []byte)(int,error){return 1,io.EOF}`, `n,e:=io.ReadAtLeast(T(1),b,1);if n!=1||e!=nil{return};n,e=io.ReadFull(T(1),b);if n!=1||e!=io.ErrUnexpectedEOF{return}`},
		{"other error", `type T int;func(T)Read(b []byte)(int,error){return 1,io.ErrClosedPipe}`, `n,e:=io.ReadFull(T(1),b);if n!=1||e!=io.ErrClosedPipe{return}`},
		{"copy", `type T int;func(T)Read(b []byte)(int,error){return copy(b,"ab"),nil}`, `n,e:=io.ReadFull(T(1),b);if n!=3||e!=nil||b[0]!='a'||b[1]!='b'||b[2]!='a'{return}`},
		{"copy count", `type T int;func(T)Read(b []byte)(int,error){n:=copy(b,"ab");return n,io.EOF}`, `n,e:=io.ReadFull(T(1),b);if n!=2||e!=io.ErrUnexpectedEOF||b[0]!='a'||b[1]!='b'{return}`},
		{"more than min", `type T int;func(T)Read(b []byte)(int,error){return len(b),io.ErrClosedPipe}`, `n,e:=io.ReadAtLeast(T(1),b,1);if n!=3||e!=nil{return}`},
		{"zero progress", `type T int;func(x *T)Read(b []byte)(int,error){if *x==0{*x=1;return 0,nil};return 1,nil}`, `x:=new(T);n,e:=io.ReadFull(x,b);if n!=3||e!=nil||*x!=1{return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+readerMethods+tc.decl+"\nfunc main(){b:=make([]byte,3);r:=new(Cursor);r.N=2;"+tc.body+`;println("ok")}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRejectReadProgress(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"negative", "return -1,nil"},
		{"overflow", "return 1<<63-1,nil"},
		{"reassigned count", `k:=copy(b,"ab");k=-1;return k,nil`},
		{"arbitrary", "return int(x),nil"},
		{"named", "n = -1;return"},
		{"deferred", "defer func(){n=-1}();return 1,nil"},
		{"changed length", "b=make([]byte,5);return len(b),nil"},
		{"mixed", "if len(b)>1{return -1,nil};return 1,nil"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "io"
type T int
func(x T)Read(b []byte)(n int,e error){`+tc.body+`}
func main(){b:=make([]byte,3);io.ReadFull(T(-1),b)}`)
			rejectProfiles(t, dir)
		})
	}
}

// Vary the available input, request size, termination error, delivery
// of an error with the final byte, and transient zero-progress reads.
// Check the result and side effects against the count, without simulating
// the loop or invoking another reader as the oracle.
func TestReadAtLeastMatrix(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "io"
type source struct{ left, mode, calls int }
func(s *source) Read(b []byte)(int,error){
	s.calls++
	if s.mode&4!=0 && s.calls%2==1{return 0,nil}
	if s.left==0{
		if s.mode&1==0{return 0,io.EOF}
		return 0,io.ErrClosedPipe
	}
	if len(b)==0{return 0,io.ErrShortBuffer}
	b[0]=byte(s.left)
	s.left--
	if s.left==0 && s.mode&2!=0 {
		if s.mode&1==0{return 1,io.EOF}
		return 1,io.ErrClosedPipe
	}
	return 1,nil
}
func check(avail,req,mode int)bool{
	r:=new(source)
	r.left=avail
	r.mode=mode
	var buf [16]byte
	n,e:=io.ReadAtLeast(r,buf[:],req)
	if req>16{return n==0&&e==io.ErrShortBuffer&&r.calls==0}
	want:=min(avail,max(0,req))
	calls:=want
	if req>avail && (avail==0||mode&2==0){calls++}
	if mode&4!=0{calls*=2}
	if n!=want||r.left!=avail-want||r.calls!=calls{return false}
	for i,v:=range buf{
		if i<want{
			if int(v)!=avail-i{return false}
		}else if v!=0{return false}
	}
	if want>=req{return e==nil}
	if mode&1!=0{return e==io.ErrClosedPipe}
	if want==0{return e==io.EOF}
	return e==io.ErrUnexpectedEOF
}
func main(){
	for avail:=range 19{
		for k:=range 20{
			for mode:=range 8{
				if !check(avail,k-1,mode){return}
			}
		}
	}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestInterfaceTemplateLibrary(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "io"
func Next(r io.Reader,b []byte)(int,error){return io.ReadFull(r,b)}`)
	for _, pkg := range []string{"io", "./leaf"} {
		if out, err := build(t, dir, "-ownership", pkg); err != nil {
			t.Fatalf("building %s: %v\n%s", pkg, err, out)
		}
	}
	write(t, dir, "leaf/leaf.go", `package leaf
import "io"
var saved io.Reader
func Next(r io.Reader,b []byte)(int,error){saved=r;return r.Read(b)}`)
	if out, err := build(t, dir, "-ownership", "./leaf"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
		t.Fatalf("unchecked interface store: %v\n%s", err, out)
	}
}
