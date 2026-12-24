// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestBufferedConstruction(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("bufio";"io";"strings")
func report(n int){
 defer func(){if recover()!=nil{println("panic")}}()
 r:=bufio.NewReaderSize(strings.NewReader("data"),n)
 w:=bufio.NewWriterSize(io.Discard,n)
 if r.Buffered()!=0 || w.Buffered()!=0 || w.Available()!=w.Size(){return}
 println(r.Size(),w.Size())
}
func main(){
 r:=bufio.NewReader(strings.NewReader(""))
 w:=bufio.NewWriter(io.Discard)
 println(r.Size(),w.Size())
 report(-1)
 report(0)
 report(1)
 report(16)
 report(17)
 report(131073)
}`)
	checkProfiles(t, dir, "4096 4096\n16 4096\n16 4096\n16 1\n16 16\n17 17\n131073 131073\n")
}

func TestBufferedReuse(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("bufio";"io";"strings")
func main(){
 r:=bufio.NewReaderSize(strings.NewReader(""),8192)
 same:=bufio.NewReader(r)
 w:=bufio.NewWriter(io.Discard)
 other:=bufio.NewWriterSize(w,4096)
 println(same.Size(),r.Size(),other.Available(),w.Size())
}`)
	checkProfiles(t, dir, "8192 8192 4096 4096\n")
}

const guardedRecord = `package leaf
type Source interface{Get()int}
type Counter int
func(c Counter)Get()int{return int(c)}
type State struct{In Source;Buf []byte; N int}
func(s *State)Get()int{return s.N}
func(s *State)init(n int,r Source,b []byte){*s=State{Buf:b,N:n,In:r}}
func Build(input Source,n int)*State{
 x,ok:=input.(*State)
 if ok && cap(x.Buf)>=n{return x}
 if n<=0{n=3}
 s:=new(State)
 s.init(n,input,make([]byte,max(1,n)))
 return s
}
func New(input Source)*State{return Build(input,2)}
`

func TestConstructionIdentity(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/state.go", guardedRecord)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 a:=leaf.Build(leaf.Counter(7),0)
 b:=leaf.New(a)
 b.N++
 b.Buf[0]=42
 println(a.Get(),b.Get(),a.Buf[0])
}`)
	checkProfiles(t, dir, "4 4 42\n")
}

func TestConstructionReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"not enough space", "a:=leaf.Build(leaf.Counter(1),1);b:=leaf.New(a);println(b.Get())"},
		{"modified header", "a:=leaf.Build(leaf.Counter(1),4);a.Buf=a.Buf[:0:1];b:=leaf.New(a);println(b.Get())"},
		{"changing receiver", "var s leaf.Source=leaf.Counter(1);a:=leaf.Build(s,1);s=a;b:=leaf.New(s);println(b.Get())"},
		{"closure", "a:=leaf.Build(leaf.Counter(1),4);b:=leaf.New(a);go func(){b.N++}();a.N++"},
		{"effectful size", "a:=leaf.Build(leaf.Counter(1),4);b:=leaf.Build(a,change(a));println(b.Get())"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/state.go", guardedRecord)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func change(a *leaf.State) int{a.N++;return 1}
func main(){`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestConstructionSentinel(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/state.go", `package leaf
import "io"
type State struct{ Output io.Writer; N int }
func New(w io.Writer,n int)*State{
    if io.EOF!=nil { n=3 }
    return &State{Output:w,N:n}
}`)
	write(t, dir, "main.go", `package main
import ("io";"example.org/check/leaf")
func main(){s:=leaf.New(io.Discard,4);println(s.N)}`)
	checkProfiles(t, dir, "3\n")
}
