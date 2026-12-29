// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const bufferedPair = `package main
import("bufio";"strings")
type sink int
func(sink) Write(p []byte)(int,error){println(string(p));return len(p),nil}
`

func TestRecordProtocol(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"duplex", `x,e:=rw.ReadByte()
   f:=rw.WriteByte(x)
   g:=rw.Flush()
   println(x,e==nil,f==nil,g==nil,r.Buffered(),w.Buffered())`, "h\n104 true true true 4 0\n"},
		{"forward", `x,e:=rw.Reader.ReadByte()
   n,f:=rw.WriteTo(sink(1))
   println(x,e==nil,n,f==nil,w.Buffered())`, "ello\n104 true 4 true 0\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", bufferedPair+`func main(){
    r:=bufio.NewReader(strings.NewReader("hello"))
    w:=bufio.NewWriter(sink(1))
    rw:=bufio.NewReadWriter(r,w)
   `+tc.body+"}")
			checkProfiles(t, dir, tc.want)
		})
	}
}

const pairSource = bufferedPair + `
type Pair struct {A,B *bufio.Reader}
func Join(b,a *bufio.Reader)*Pair{return &Pair{B:b,A:a}}
func main(){
 r:=bufio.NewReader(strings.NewReader("hello"))
 w:=bufio.NewReader(strings.NewReader("bye"))
`
const readPair = `
 x,e:=p.A.ReadByte()
 y,f:=p.B.ReadByte()
 println(x,e==nil,y,f==nil,r.Buffered(),w.Buffered())
}`

func TestRecordBundle(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"reordered", "p:=Join(r,w)", "98 true 104 true 4 2\n"},
		{"shared", "p:=Join(r,r)", "104 true 101 true 3 0\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", pairSource+tc.body+readPair)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestRecordBundleReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"field", "p.A=r"},
		{"address", "q:=&p.A;*q=r"},
		{"alias", "q:=p;q.A=r"},
		{"input", "w=r"},
		{"replacement", "p=Join(w,r)"},
		{"capture", "inspect:=func(){println(p.A.Buffered())};inspect()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", pairSource+"p:=Join(r,w);"+tc.body+readPair)
			rejectProfiles(t, dir)
		})
	}
}

// Confirm that the reader's optional method wins over the writer's,
// that the writer is tried next, and that a plain reader runs to EOF.
func TestRecordProtocolOrder(t *testing.T) {
	for _, tc := range []struct{ name, methods, body, want string }{
		{"source", `func(s *source)WriteTo(w io.Writer)(int64,error){
    b:=[]byte("source")
    n,e:=w.Write(b)
    return int64(n),e
   }
   func(d sink)ReadFrom(r io.Reader)(int64,error){println("wrong");return 1,nil}`,
			`r:=bufio.NewReader(p);n,e:=r.WriteTo(sink(1))`, "source\n6 true\n"},
		{"sink", `func(d sink)ReadFrom(r io.Reader)(int64,error){println("sink");return 5,nil}`,
			`r:=bufio.NewReader(p);n,e:=r.WriteTo(sink(1))`, "sink\n5 true\n"},
		{"readFrom", `func(d sink)ReadFrom(r io.Reader)(int64,error){println("sink");return 5,nil}`,
			`w:=bufio.NewWriter(sink(1));n,e:=w.ReadFrom(p)`, "sink\n5 true\n"},
		{"fallback", "", `r:=bufio.NewReader(p);n,e:=r.WriteTo(sink(1))`, "x\nx\n2 true\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import ("bufio";"io")
type sink int
func(sink)Write(p []byte)(int,error){println(string(p));return len(p),nil}
type source struct{count int}
func(s *source)Read(b []byte)(int,error){
 if len(b)<1||s.count==0{return 0,io.EOF}
 s.count--;b[0]='x';return 1,nil
}
`+tc.methods+`
func main(){
 defer func(){if recover()!=nil{println("panic")}}()
 p:=new(source)
 p.count=2
 `+tc.body+`
 println(n,e==nil)
}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestRecordProtocolImport(t *testing.T) {
	for _, tc := range []struct{ name, method, want string }{
		{"present", `func(d dst)WriteString(s string)(int,error){println(s);return len(s),nil}`, "sample\n6 true\n"},
		{"absent", "", "0 false\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "out/out.go", `package out
import "io"
type Writer struct{W io.Writer}
func New(w io.Writer)*Writer{return &Writer{W:w}}
func(b *Writer)Send(s string)(int,error){
 if sw,ok:=b.W.(io.StringWriter);ok{n,e:=sw.WriteString(s);return n,e}
 return 0,io.ErrShortWrite
}`)
			write(t, dir, "main.go", `package main
import "example.org/check/out"
type dst int
func(dst)Write(p []byte)(int,error){println("wrong");return len(p),nil}
`+tc.method+`
func main(){w:=out.New(dst(3));n,e:=w.Send("sample");println(n,e==nil)}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

const optionalSource = `package main
import "io"
type dst int
func(d dst)Write(p []byte)(int,error){return len(p),nil}
func(d dst)WriteString(s string)(int,error){return len(s)+int(d),nil}
type plain int
func(plain)Write(p []byte)(int,error){return len(p),nil}
func allowed() bool {println("test");return true}
func main(){
`

func TestRecordProtocolGuard(t *testing.T) {
	for _, tc := range []struct{ name, value, want string }{
		{"present", "dst(1)", "test\n6 true\n"},
		{"absent", "plain(2)", "fallback\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", optionalSource+"var a io.Writer="+tc.value+`
    w:=a
    sw,ok:=w.(io.StringWriter)
    if ok && allowed(){
     n,e:=sw.WriteString("hello")
     println(n,e==nil)
    }else{println("fallback")}
   }`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestRecordProtocolGuardReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"overwritten", "w=plain(2);sw,ok:=w.(io.StringWriter)"},
		{"copy", "a:=w;w=plain(2);sw,ok:=a.(io.StringWriter)"},
		{"result", "sw,ok:=w.(io.StringWriter);ok=false"},
		{"escape", "sw,ok:=w.(io.StringWriter);println(sw!=nil)"},
		{"capture", "sw,ok:=w.(io.StringWriter);inspect:=func(){println(ok)};inspect()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", optionalSource+"var w io.Writer=dst(1);"+tc.body+`
    if ok{n,e:=sw.WriteString("hello");println(n,e==nil)}
   }`)
			rejectProfiles(t, dir)
		})
	}
}

func TestRecordProtocolWriteError(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("bufio";"io";"strings")
type short int
func(short)Write(p []byte)(int,error){if len(p)==0{return 0,nil};println(string(p));return 1,io.ErrShortWrite}
func main(){
 defer func(){if recover()!=nil{println("unexpected panic")}}()
 r:=bufio.NewReader(strings.NewReader("hello"))
 x,e:=r.ReadByte()
 n,f:=r.WriteTo(short(1))
 println(x,e==nil,n,f==io.ErrShortWrite,r.Buffered())
}`)
	checkProfiles(t, dir, "ello\n104 true 1 true 3\n")
}
