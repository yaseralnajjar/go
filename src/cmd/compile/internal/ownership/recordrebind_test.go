// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestBufferedRebind(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import (
 "bufio"
 "strings"
)
type sink int
func (s sink) Write(p []byte)(int,error) {
 println(int(s),len(p))
 return len(p),nil
}
func main(){
 var r bufio.Reader
 r.Reset(strings.NewReader("abc"))
 a,e:=r.ReadByte()
 r.Reset(&r)
 b,f:=r.ReadByte()
 r.Reset(strings.NewReader("d"))
 c,g:=r.ReadByte()
 println(a,b,c,e==nil,f==nil,g==nil)

 var w bufio.Writer
 w.Reset(sink(1))
 w.WriteByte(a)
 w.Reset(sink(2))
 w.WriteByte(b)
 w.Reset(&w)
 w.WriteByte(c)
 println(w.Flush()==nil)
}`)
	checkProfiles(t, dir, "97 98 100 true true true\n2 2\ntrue\n")
}

const reboundRecord = `package main
type Sink interface { Push(int) int }
type Out int
func (v Out) Push(n int) int { return int(v)+n }
type Box struct { data []byte; out Sink; size int; err error }
func (b *Box) Push(n int) int { b.size++; return b.out.Push(n) }
func (b *Box) init(data []byte, s Sink) { *b=Box{data:data, out:s} }
func next() Out { println("next"); return 3 }
`

// The initializer reuses the backing array and clears omitted fields.
// A self-call must leave both the old destination and the count intact.
func TestRecordRebind(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", reboundRecord+`
func (b *Box) Reset(s Sink) {
 if s==b { return }
 if b.data==nil { b.data=make([]byte,16) }
 b.init(b.data,s)
}
func main(){
 b:=Box{out:Out(7),data:make([]byte,8)}
 b.data[0]=9
 a:=b.Push(1)
 b.Reset(&b)
 c:=b.Push(2)
 println(a,c,b.size)
 b.Reset(next())
 d:=b.Push(2)
 println(d,b.size,b.data[0],len(b.data))
}`)
	checkProfiles(t, dir, "8 9 2\nnext\n5 1 9 8\n")
}

func TestRecordRebindReject(t *testing.T) {
	for _, tc := range []struct{ name, guard, setup, arg string }{
		{"side effect", "if b==s { b.size++; return }", "", "&b"},
		{"different receiver", "if b==s { return }", "other:=Box{out:Out(12)}", "&other"},
		{"aliased receiver", "if b==s { return }", "alias:=&b", "alias"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", reboundRecord+`
func (b *Box) Reset(s Sink) {
 `+tc.guard+`
 b.out=s
 b.size=0
}
func main(){
 b:=Box{out:Out(7)}
 `+tc.setup+`
 b.Reset(`+tc.arg+`)
 println(b.Push(1),b.size)
}`)
			rejectProfiles(t, dir)
		})
	}
}

// A non-nil empty slice differs from the zero value. A conditional
// header write must invalidate the proof from the initial allocation.
func TestRecordRebindNil(t *testing.T) {
	for _, tc := range []struct{ name, setup, want string }{
		{"untouched", "var b Box", "16\n"},
		{"empty", "b:=Box{data:make([]byte,0),out:Out(1)}", "0\n"},
		{"resliced", "b:=Box{data:make([]byte,8),out:Out(1)};b.data=b.data[:0]", "0\n"},
		{"conditional", "b:=Box{data:make([]byte,8),out:Out(1)};if b.size==0{b.data=nil}", "16\n"},
		{"effect", "b:=Box{data:make([]byte,8),out:Out(1)};if b.size++; b.data==nil{return};println(b.size)", "1\n8\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", reboundRecord+`
func (b *Box) Reset(s Sink) {
 if nil==b.data { b.data=make([]byte,16) }
 b.out=s
 b.size=0
}
func main(){
 `+tc.setup+`
 b.Reset(Out(3))
 println(len(b.data))
}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}
