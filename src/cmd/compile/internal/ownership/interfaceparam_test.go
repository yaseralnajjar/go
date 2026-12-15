// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const parameterMethods = "package main\n" + readerMethods + `
func read(r io.Reader, buf []byte)(int,error){return r.Read(buf)}
`

func TestInterfaceParameters(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"pointer", "", "r:=new(Cursor);r.N=42;n,e:=read(r,b);if e!=nil||n!=1||b[0]!=42||r.N!=41{return}"},
		{"value", "", "n,e:=read(Source(42),b);if e!=nil||n!=1||b[0]!=42{return}"},
		{"loop", "", "r:=new(Cursor);r.N=2;for i:=range 2{n,e:=read(r,b);if n!=1||e!=nil||int(b[0])!=2-i{return}};n,e:=read(r,b);if n!=0||e!=io.EOF{return}"},
		{"two sites", "", "r:=new(Cursor);s:=new(Cursor);s.N=42;n,e:=read(r,b);if n!=0||e!=io.EOF{return};n,e=read(s,b);if n!=1||e!=nil||b[0]!=42{return}"},
		{"forwarding", `func forward(b []byte,r io.Reader)(int,error){return read(r,b)}`, `r:=new(Cursor);r.N=42;n,e:=forward(b,r);if n!=1||e!=nil||b[0]!=42{return}`},
		{"two steps", `func top(r io.Reader,b []byte)(int,error){return next(b,r)}
 func next(b []byte,r io.Reader)(int,error){return read(r,b)}`, `n,e:=top(Source(42),b);if n!=1||e!=nil||b[0]!=42{return}`},
		{"local pointer", "", "s:=new(Cursor);s.N=2;var r io.Reader=s;n,e:=read(r,b);if n!=1||e!=nil||b[0]!=2{return};n,e=r.Read(b);if n!=1||e!=nil||b[0]!=1{return}"},
		{"snapshot", "", "s:=Source(42);var r io.Reader=s;s=1;n,e:=read(r,b);if n!=1||e!=nil||b[0]!=42||s!=1{return}"},
		{"updated slot", "", "var r io.Reader=Source(1);r=Source(42);n,e:=read(r,b);if n!=1||e!=nil||b[0]!=42{return}"},
		{"two receivers", `func pair(r io.Reader,b []byte,s io.Reader)(int,error){n,e:=read(r,b);if e!=nil{return n,e};return s.Read(b)}`, `c:=new(Cursor);c.N=42;n,e:=pair(Source(1),b,c);if n!=1||e!=nil||b[0]!=42||c.N!=41{return}`},
		{"ordered", `func pick(x *int) Source{*x++;return Source(*x)}
func arg(x *int)int{*x++;return *x}
func ordered(r io.Reader,x int,b []byte)(int,error){if x!=2{return 0,io.ErrShortBuffer};return read(r,b)}`, `x:=0;n,e:=ordered(pick(&x),arg(&x),b);if n!=1||e!=nil||b[0]!=1||x!=2{return}`},
		{"empty buffer", "", `n,e:=read(Source(1),b[:0]);if n!=0||e!=io.ErrShortBuffer{return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", parameterMethods+tc.decl+"\nfunc main(){b:=make([]byte,1);"+tc.body+`;println("ok")}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRejectInterfaceParameters(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"conflict", "", "r:=new(Cursor);read(r,b);read(Source(2),b)"},
		{"local conflict", "", "var r io.Reader=Source(1);r=Other(2);read(r,b)"},
		{"uninitialized", "", "var r io.Reader;read(r,b)"},
		{"pointer reassigned", "", "r:=new(Cursor);s:=new(Cursor);var x io.Reader=r;x=s;read(x,b)"},
		{"local capture", "", "var r io.Reader=Source(1);read(r,b);f:=func(){read(r,b)};f()"},
		{"forwarded overlap", `func relay(r io.Reader,b []byte)(int,error){return read(r,b)}`, `r:=new(Cursor);x:=&r.N;relay(r,b);_=*x`},
		{"exported", `func Forward(r io.Reader,b []byte)(int,error){return read(r,b)}`, `Forward(Source(1),b)`},
		{"method value", `func relay(r io.Reader,b []byte){f:=r.Read;f(b);read(r,b)}`, `relay(Source(1),b)`},
		{"nil", "", "read(nil,b)"},
		{"transitive conflict", `func relay(r io.Reader,b []byte)(int,error){return read(r,b)}`, `r:=new(Cursor);relay(r,b);read(Source(2),b)`},
		{"indirect", "", "f:=read;f(Source(1),b)"},
		{"defer", "", "defer read(Source(1),b)"},
		{"worker", "", "go read(Source(1),b)"},
		{"moved", "", "c:=make(chan *Cursor,1);r:=new(Cursor);c<-r;read(r,b)"},
		{"write overlap", "", "r:=new(Cursor);r.N=2;x:=&r.N;read(r,b);_=*x"},
		{"capture", `func relay(r io.Reader,b []byte){f:=func(){read(r,b)};f()}`, `relay(Source(1),b)`},
		{"assert", `func relay(r io.Reader,b []byte){_=r.(Source);read(r,b)}`, `relay(Source(1),b)`},
		{"store", `func relay(r io.Reader,b []byte){r=Source(1);read(r,b)}`, `relay(Source(1),b)`},
		{"escape", `var saved io.Reader
 func relay(r io.Reader,b []byte){saved=r;read(r,b)}`, `relay(Source(1),b)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", parameterMethods+tc.decl+"\nfunc main(){b:=make([]byte,1);"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestInterfaceArgumentSnapshot(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type I interface { M()int }
type N int
func(n N) M()int{return int(n)}
func f(x I)int{return x.M()}
func main(){n:=N(1);var x I=n;n++;if f(x)==1&&f(n)==2{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}
