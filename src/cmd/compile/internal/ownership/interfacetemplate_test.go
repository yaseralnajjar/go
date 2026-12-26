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
		{"indirect", read, `f:=leaf.Read;fp:=&f;(*fp)(Source(1),b)`},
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

// Both clients import the same dispatch package. A method used only
// by the second client must not retain the first client's unrelated
// implementation. Switching clients must also invalidate the archive.
func TestSiblingInterfaceTemplates(t *testing.T) {
	dir := setup(t)
	write(t, dir, "dispatch/dispatch.go", `package dispatch
type Source interface{Get()int}
type Sink interface{Put()int}
func Read(x Source)int{return x.Get()}
func Write(x Sink)int{return x.Put()}
`)
	write(t, dir, "source/source.go", `package source
type N int
func(n N)Get()int{return int(n)}
func(n N)Put()int{m:=make(map[float64]int);m[0]=int(n);return m[0]}
`)
	write(t, dir, "right/right.go", `package right
import "example.org/check/dispatch"
type D int
func(d D)Put()int{return int(d)}
func Run()int{return dispatch.Write(D(2))}
`)
	write(t, dir, "main.go", `package main
import("example.org/check/left";"example.org/check/right")
func main(){if left.Run()+right.Run()==42{println("ok")}}
`)
	selectCall := func(name string) {
		write(t, dir, "left/left.go", `package left
import("example.org/check/dispatch";"example.org/check/source")
func Run()int{return dispatch.`+name+"(source.N(40))}")
	}
	selectCall("Read")
	checkProfiles(t, dir, "ok\n")
	selectCall("Write")
	rejectProfilesWith(t, dir, "source/source.go:")
	selectCall("Read")
	checkProfiles(t, dir, "ok\n")
}

// The same library calls an imported template with a pointer and a
// value, then forwards another receiver through its own exported body.
// Reusing the checked copy as the exported signature would break one
// of the callers or lose a write through the cursor.
func TestLibraryInterfaceInstances(t *testing.T) {
	dir := setup(t)
	write(t, dir, "input/input.go", `package input
import "io"
func Fill(r io.Reader,p []byte)(int,error){return io.ReadFull(r,p)}
`)
	write(t, dir, "decoder/decoder.go", "package decoder\nimport \"example.org/check/input\"\n"+readerMethods+`
func Decode()int{
 r:=new(Cursor)
 r.N=2
 buf:=make([]byte,2)
 n,err:=input.Fill(r,buf)
 if n!=2||err!=nil||r.N!=0||buf[0]!=2||buf[1]!=1{return -1}
 var s io.Reader=Source(9)
 s=Source(0)
 m,e:=input.Fill(s,buf)
 if m!=0||e!=io.EOF{return -2}
 return 42
}
func Forward(r io.Reader,p []byte)(int,error){return input.Fill(r,p)}
`)
	write(t, dir, "main.go", "package main\nimport \"example.org/check/decoder\"\n"+readerMethods+`
func main(){
 b:=make([]byte,1)
 n,e:=decoder.Forward(Source(9),b)
 if decoder.Decode()==42&&n==1&&e==nil&&b[0]==9{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestLibraryInterfaceInstancesReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"unknown", "var v dispatch.Value;return dispatch.Get(v)"},
		{"call alias", "f:=dispatch.Get;fp:=&f;return (*fp)(N(2))"},
		{"different receivers", "var x dispatch.Value=N(1);if flag{x=other(2)};return dispatch.Get(x)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "dispatch/dispatch.go", `package dispatch
type Value interface{Value()int}
func Get(x Value)int{return x.Value()}`)
			write(t, dir, "left/left.go", `package left
import "example.org/check/dispatch"
type N int
func(n N)Value()int{return int(n)}
type other int
func(n other)Value()int{return int(n)+3}
func Run(flag bool)int{`+tc.body+"}")
			write(t, dir, "main.go", `package main
import "example.org/check/left"
func main(){println(left.Run(true))}`)
			rejectProfiles(t, dir)
		})
	}
}

// The defining package knows neither concrete receiver. The importer
// must check both instances, including the short read that returns a
// nonempty view and an error together.
func TestInterfaceViews(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "io"
func Block(r io.Reader, p []byte) ([]byte,error) {
	n,err:=io.ReadFull(r,p)
	return p[:n],err
}
func Split(p []byte,r io.Reader)([]byte,int,[]byte) {
	n,_:=r.Read(p)
	if n<0 || n>len(p) {return nil,0,nil}
	return p[:n],n,p[n:]
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
`+readerMethods+`
func block(p []byte,r io.Reader)([]byte,error){return leaf.Block(r,p)}
func main(){
	p:=make([]byte,3)
	r:=new(Cursor)
	r.N=2
	v,e:=block(p,r)
	if e!=io.ErrUnexpectedEOF || len(v)!=2 || v[0]!=2 || v[1]!=1 || r.N!=0 {return}
	w,err:=block(p,Source(5))
	if err!=nil || len(w)!=3 || w[2]!=5 {return}
	a,n,b:=leaf.Split(p,Source(7))
	if n!=1 || len(a)!=1 || a[0]!=7 || len(b)!=2 || b[0]!=5 {return}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRejectInterfaceViews(t *testing.T) {
	for _, tc := range []struct{ name, results, body string }{
		{"mixed owner and view", "if e!=nil{return p,e};return make([]byte,1),e", "v,_:=leaf.F(r,p,q);println(len(v))"},
		{"different sources", "if e!=nil{return q,e};return p,e", "v,_:=leaf.F(r,p,q);println(len(v))"},
		{"overlap", "return p,e", "v,_:=leaf.F(r,p,q);pair(v,p)"},
		{"ignored error", "return p,e", "v,_:=leaf.F(r,p,q);p=append(p,1);println(len(v))"},
		{"indirect", "return p,e", "f:=leaf.F;fp:=&f;v,_:=(*fp)(r,p,q);println(len(v))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
import "io"
func F(r io.Reader,p,q []byte)([]byte,error){_,e:=r.Read(p);`+tc.results+`}`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
`+readerMethods+`
func pair(a,b []byte){if len(a)>0&&len(b)>0{a[0]=1;b[0]=2}}
func main(){r:=Source(1);p:=make([]byte,131073);q:=make([]byte,3);`+tc.body+`}`)
			rejectProfilesWith(t, dir, "ownership:")
		})
	}
}

// Two packages can seal identically spelled interfaces independently.
// The method selected by the importing template retains its package
// identity, including the writes made through a pointer receiver.
func TestSealedInterfaceTemplates(t *testing.T) {
	dir := setup(t)
	for _, name := range []string{"first", "second"} {
		value := "1"
		if name == "second" {
			value = "2"
		}
		write(t, dir, name+"/api.go", "package "+name+`
type Counter struct{N int}
type Stepper interface{step()}
func (c *Counter) step(){c.N+=`+value+`}
func Step(s Stepper){s.step()}
`)
	}
	write(t, dir, "main.go", `package main
import("example.org/check/first";"example.org/check/second")
func main(){
 var a first.Counter
 var b second.Counter
 first.Step(&a)
 second.Step(&b)
 println(a.N,b.N)
}`)
	checkProfiles(t, dir, "1 2\n")
	write(t, dir, "main.go", `package main
import "example.org/check/first"
func main(){
 c:=new(first.Counter)
 alias:=&c.N
 first.Step(c)
 println(*alias)
}`)
	rejectProfiles(t, dir)
}

// The same source bodies are instantiated in the declaring package and
// in its importer. Each position can have a different concrete type,
// even when multiple arguments have the same static interface type.
func TestLibraryReceiverTuples(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "reflect"
type Reader interface{Get() int}
type A int
type B int
func(x A)Get()int{return int(x)}
func(x B)Get()int{return int(x)*2}
func(x A)Plus(y Reader)int{return int(x)+y.Get()}
func(x A)String()string{if x>0{return "ok"};return "zero"}
func Label(x int)string{return A(x).String()}
func mix(a Reader, extra int, b,c,d Reader)int{return extra+1000*a.Get()+100*b.Get()+10*c.Get()+d.Get()}
func Combine(a,b,c,d Reader)int{return mix(a,7,c,b,d)}
func Width(v any)uintptr{return reflect.TypeOf(v).Size()}
func Widths()uintptr{return Width(A(0))+Width(true)}
type Plus interface{Plus(Reader)int}
func Read(x,y Reader)int{
 if p,ok:=x.(Plus);ok{return p.Plus(y)}
 return x.Get()
}
var Sum=A(2).Plus(B(20))
func Exercise()int{return Read(A(2),B(20))+Read(B(2),A(20))}
func Run()int{return Combine(A(1),A(2),B(2),B(4))+Combine(B(1),B(2),A(2),A(4))}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type N int
func(x N)Get()int{return int(x)+1}
func main(){
 println(leaf.Run(),leaf.Combine(N(1),N(2),N(3),N(4)))
 println(leaf.Label(2),leaf.A(0).String(),leaf.Widths(),leaf.Width(uint16(0)))
 println(leaf.Sum,leaf.Exercise(),leaf.Read(N(9),N(0)),leaf.A(2).Plus(N(39)))
}`)
	checkProfiles(t, dir, "3686 2442\nok zero 9 2\n42 46 10 42\n")
}

// Calls with mutable borrows must still be checked in every instance.
func TestLibraryReceiverLoans(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){b:=make([]byte,2);n,e:=leaf.Run(b);println(n,e==nil,b[0])}`)
	const source = `package leaf
import "io"
type S int
func(s S)Read(b []byte)(int,error){if len(b)==0{return 0,nil};b[0]=byte(s);return 1,nil}
func Read(r io.Reader,b []byte)(int,error){return r.Read(b)}
func Run(b []byte)(int,error){return Read(S(42),b)}`
	write(t, dir, "leaf/leaf.go", source)
	checkProfiles(t, dir, "1 true 42\n")
	for _, tc := range []struct{ name, from, to string }{
		{"saveBuffer", "b[0]=byte(s)", "saved=b; b[0]=byte(s)"},
		{"saveReceiver", "return r.Read(b)", "slot=r; return r.Read(b)"},
		{"otherIndex", "b[0]=byte(s)", "b[3]=byte(s)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decl := strings.Replace(source, tc.from, tc.to, 1)
			if tc.name == "saveBuffer" {
				decl += "\nvar saved []byte"
			}
			if tc.name == "saveReceiver" {
				decl += "\nvar slot io.Reader"
			}
			write(t, dir, "leaf/leaf.go", decl)
			rejectProfiles(t, dir)
		})
	}
}

func TestLibraryReceiverCycle(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
type Reader interface{Get()int}
type A int
type B int
func(a A)Get()int{return int(a)}
func(b B)Get()int{return int(b)}
func first(a,b,c Reader)int{return second(b,c,a)}
func second(a,b,c Reader)int{return first(a,b,c)}
func Run()int{return first(A(1),B(2),A(3))}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){println(leaf.Run())}`)
	rejectProfiles(t, dir)
}
