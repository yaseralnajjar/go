// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const streamBuffer = `package stream
import "io"
type Buffer struct {
    Input io.Reader
    Data []byte
    Used int
    Err error
}
func (s *Buffer) Fill() (int,error) {
    if s.Used<0 || s.Used>len(s.Data){return 0,io.ErrShortBuffer}
    n,err:=s.Input.Read(s.Data[s.Used:])
    s.Used+=n
    s.Err=err
    return n,err
}
`

// The concrete type and the selector that demands its method occur
// in different dependencies. No call in the client names Read.
func TestRecordDispatch(t *testing.T) {
	dir := setup(t)
	write(t, dir, "stream/buffer.go", streamBuffer)
	write(t, dir, "main.go", `package main
import ("example.org/check/stream";"strings";"io")
func main(){
    s:=stream.Buffer{Input:strings.NewReader("abc"),Data:make([]byte,8),Used:1}
    n,e:=s.Fill()
    if e!=nil||s.Err!=nil||n!=3||s.Used!=4||s.Data[1]!='a'||s.Data[3]!='c'{return}
    m,f:=s.Fill()
    if f!=io.EOF||s.Err!=io.EOF||m!=0||s.Used!=4{return}
    s.Used=-1
    k,g:=s.Fill()
    if k!=0||g!=io.ErrShortBuffer||s.Err!=io.EOF{return}
    println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRecordDispatchComposition(t *testing.T) {
	dir := setup(t)
	write(t, dir, "stream/buffer.go", `package stream
import "io"
type Pair struct { Input io.Reader; Data []byte; N int; Err error }
func (p *Pair) read(other *Pair)(int,error){
    if p.Err!=nil{return 0,p.Err}
    return p.Input.Read(other.Data)
}
func (p *Pair) Copy(dst *Pair) {
    n,e:=p.read(dst)
    dst.N,dst.Err=n,e
}`)
	write(t, dir, "main.go", `package main
import ("example.org/check/stream";"strings";"io")
func main(){
    from:=stream.Pair{Input:strings.NewReader("abc"),Data:make([]byte,2)}
    to:=stream.Pair{Data:make([]byte,1)}
    from.Copy(&to)
    if to.N!=1||to.Err!=nil||to.Data[0]!='a'{return}
    from.Copy(&from)
    if from.N!=2||from.Err!=nil||from.Data[0]!='b'||from.Data[1]!='c'{return}
    from.Copy(&to)
    if to.N!=0||to.Err!=io.EOF{return}
    println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRecordDispatchState(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Operation interface{Apply(int)int}
type Add int
func(a Add) Apply(n int)int{return int(a)+n}
type Mul int
func(m Mul) Apply(n int)int{return int(m)*n}
type Fold struct{ Op Operation; Value int }
func(s *Fold) Update() int {next:=s.Op.Apply(s.Value);s.Value=next;return next}
func main(){
 s:=Fold{Op:Add(1),Value:6}
 a:=s.Update()
 s.Op=Mul(6)
 b:=s.Update()
 println(a,b,s.Value)
}`)
	checkProfiles(t, dir, "7 42 42\n")
}

func TestRecordDispatchReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"method value", "saved:=s.Input.Read;return saved(s.Data)"},
		{"builtin before deferred", "println(s.N);defer s.Input.Read(s.Data);return 0,nil"},
		{"deferred", "defer s.Input.Read(s.Data);return 0,nil"},
		{"concurrent", "go s.Input.Read(s.Data);return 0,nil"},
		{"unverified bound", "return s.Input.Read(s.Data[s.N:])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import ("io";"strings")
type State struct{ Input io.Reader; Data []byte; N int }
func(s *State) Read()(int,error){`+tc.body+`}
func run(n int){
 s:=State{Input:strings.NewReader("a"),Data:make([]byte,1),N:n}
 i,e:=s.Read()
 if e==nil{println(i)}
}
func main(){run(2)}`)
			rejectProfiles(t, dir)
		})
	}
}

// Both calls pass a stored receiver and an input with an independent
// dynamic type. Forward only the current header. Mutating the source
// after the first call must be visible to the next call.
func TestRecordDispatchForward(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "io"
type output int
func (o output) Write(b []byte)(int,error){println(o,string(b));return len(b),nil}
type stream struct{w io.Writer}
func open(w io.Writer)*stream{return &stream{w:w}}
func (s *stream) Add(v any) error {return publish(s.w,v)}
func publish(w io.Writer,v any)error {
	switch x:=v.(type){
	case []byte: _,e:=w.Write(x);return e
	case string:b:=[]byte(x);_,e:=w.Write(b);return e
	default:return io.ErrShortWrite
	}
}
func main(){
	b:=[]byte("one")
	if e:=open(output(1)).Add(b);e!=nil{return}
	b[0]='O'
	s:=open(output(2))
	if e:=s.Add("two");e!=nil{return}
	if e:=s.Add(b);e!=nil{return}
	println("ok")
}`)
	checkProfiles(t, dir, "1 one\n2 two\n2 One\nok\n")
}

// A helper in a lazy operand must run exactly once on the first call
// and never on the second. Only the tuple's second result is a width.
func TestRecordBufferPredicate(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("errors";"unicode/utf8")
type frame struct{ buf []byte; off, end int; err error }
func ready(b []byte) bool {
	println("ready",len(b))
	return utf8.FullRune(b)
}
func (f *frame) take()(r rune, w int, err error) {
	if f.err != nil || f.off < 0 || f.end > len(f.buf) || f.off > f.end || !ready(f.buf[f.off:f.end]) {
		return 0, 0, f.err
	}
	if f.off >= f.end { return 0, 0, nil }
	r, w = utf8.DecodeRune(f.buf[f.off:f.end])
	f.off += w
	return r, w, nil
}
var stop = errors.New("stop")
func main() {
	f := frame{buf:make([]byte,2)}
	copy(f.buf,"π")
	f.end = len(f.buf)
	v,n,e := f.take()
	println(v,n,e == nil)
	f.err = stop
	a,b,c := f.take()
	println(a,b,c == stop)
}`)
	checkProfiles(t, dir, "ready 2\n960 2 true\n0 0 true\n")
}
