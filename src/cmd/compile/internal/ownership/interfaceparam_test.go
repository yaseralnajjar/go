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
		{"mixed types", "", "r:=new(Cursor);r.N=17;n,e:=read(r,b);if n!=1||e!=nil||r.N!=16||b[0]!=17{return};n,e=read(Source(2),b);if n!=1||e!=nil||b[0]!=2{return}"},
		{"mixed forwarding", `func relay(r io.Reader,b []byte)(int,error){return read(r,b)}`, `r:=new(Cursor);r.N=4;n,e:=relay(r,b);if n!=1||e!=nil||b[0]!=4{return};n,e=read(Source(5),b);if n!=1||e!=nil||b[0]!=5{return};n,e=relay(Source(7),b);if n!=1||e!=nil||b[0]!=7{return}`},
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
		{"overlapping instance", "", "r:=new(Cursor);read(Source(2),b);x:=&r.N;read(r,b);_=*x"},
		{"local conflict", "", "var r io.Reader=Source(1);r=Other(2);read(r,b)"},
		{"uninitialized", "", "var r io.Reader;read(r,b)"},
		{"pointer reassigned", "", "r:=new(Cursor);s:=new(Cursor);var x io.Reader=r;x=s;read(x,b)"},
		{"local capture", "", "var r io.Reader=Source(1);read(r,b);f:=func(){read(r,b)};f()"},
		{"forwarded overlap", `func relay(r io.Reader,b []byte)(int,error){return read(r,b)}`, `r:=new(Cursor);x:=&r.N;relay(r,b);_=*x`},
		{"exported", `func Forward(r io.Reader,b []byte)(int,error){return read(r,b)}`, `Forward(Source(1),b)`},
		{"method value", `func relay(r io.Reader,b []byte){f:=r.Read;f(b);read(r,b)}`, `relay(Source(1),b)`},
		{"nil", "", "read(nil,b)"},
		{"transitive nil", `func relay(r io.Reader,b []byte)(int,error){return read(r,b)}`, `relay(nil,b);read(Source(2),b)`},
		{"indirect", "", "f:=read;fp:=&f;(*fp)(Source(1),b)"},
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

// The same interface appears twice in each signature. Keep its
// positions distinct across a forwarding step and a package boundary.
func TestInterfaceReceiverPairs(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "io"
func Put(a io.Reader,b []byte,c io.Reader)(int,error){
    n,e:=a.Read(b)
    if e!=nil{return n,e}
    return c.Read(b)
}`)
	write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\n"+readerMethods+`
func swap(x,y io.Reader,p []byte)(int,error){return leaf.Put(y,p,x)}
func read(p []byte,x,y io.Reader)(int,error){return swap(x,y,p)}
func main(){
    b:=make([]byte,1)
    c:=new(Cursor)
    c.N=42
    n,e:=read(b,c,Source(1))
    if e!=nil||n!=1||c.N!=41||b[0]!=42{return}
    n,e=read(b,Source(2),c)
    if e!=nil||n!=1||c.N!=40||b[0]!=2{return}
    n,e=read(b,Source(3),Other(4))
    if e!=io.EOF||n!=0||c.N!=40||b[0]!=2{return}
    n,e=read(b,Source(7),Source(6))
    if e!=nil||n!=1||b[0]!=7{return}
    n,e=read(b,c,Source(8))
    if e==nil&&n==1&&b[0]==40&&c.N==39{println("ok")}
}
`)
	checkProfiles(t, dir, "ok\n")
}

func TestUnusedInterfaceHelper(t *testing.T) {
	const src = `package main
type source interface{ Value() int }
type item int
func (x item) Value()int{return int(x)}
func value(x source)int{return x.Value()}
`
	for _, tc := range []struct {
		name, body string
		reject     bool
	}{
		{"unused", `println(7)`, false},
		{"direct", `println(value(item(7)))`, false},
		{"function value", `f:=value;fp:=&f;println((*fp)(item(7)))`, true},
		{"deferred", `defer value(item(7))`, true},
		{"goroutine", `go value(item(7))`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", src+"func main(){"+tc.body+"}")
			if tc.reject {
				rejectProfiles(t, dir)
			} else {
				checkProfiles(t, dir, "7\n")
			}
		})
	}
}

func TestInterfaceHelperReachability(t *testing.T) {
	const src = `package main
type source interface{ Value() int }
type item int
func (x item) Value()int{return int(x)}
func entry(x source)int{return forward(x)}
func forward(x source)int{return value(x)}
func value(x source)int{return x.Value()}
func left(x source)int{return right(x)}
func right(x source)int{return left(x)}
`
	for _, tc := range []struct {
		name, decl, body string
		reject           bool
	}{
		{"unused", "", "println(7)", false},
		{"leaf", "", "println(value(item(7)))", false},
		{"chain", "", "println(entry(item(7)))", false},
		{"init", "func init(){println(entry(item(7)))}", "", false},
		{"indirect", "", "f:=entry;fp:=&f;println((*fp)(item(7)))", true},
		{"live cycle", "", "println(left(item(7)))", true},
		{"stored in init", "func init(){f:=entry;fp:=&f;println((*fp)(item(7)))}", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", src+tc.decl+"\nfunc main(){"+tc.body+"}")
			if tc.reject {
				rejectProfiles(t, dir)
			} else {
				checkProfiles(t, dir, "7\n")
			}
		})
	}
}
