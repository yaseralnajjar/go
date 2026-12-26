// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestBufferedDiscard(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import (
	"bufio"
	"io"
	"strings"
)

func run(n int) {
	r := bufio.NewReaderSize(strings.NewReader("0123456789abcdefghijklmnopqrstuvwxyz"), 16)
	k, e := r.Discard(n)
	println(k, e == nil, e == io.EOF, e == bufio.ErrNegativeCount, r.Buffered())
	b, f := r.ReadByte()
	println(b, f == io.EOF)
}

func main() {
	run(-1)
	run(0)
	run(1)
	run(15)
	run(16)
	run(17)
	run(36)
	run(37)
	run(1<<63 - 1)
}
`)
	checkProfiles(t, dir, `0 false false true 0
48 false
0 true false false 0
48 false
1 true false false 15
49 false
15 true false false 1
102 false
16 true false false 0
103 false
17 true false false 15
104 false
36 true false false 0
0 true
36 false true false 0
0 true
36 false true false 0
0 true
`)
}

func TestBufferedDiscardRefill(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import (
	"bufio"
	"io"
	"strings"
)

func main() {
	r := bufio.NewReaderSize(strings.NewReader("abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ"), 16)
	for i := range 10 {
		k, e := r.Discard(i + 2)
		println(k, e == io.EOF, r.Buffered())
		b, f := r.ReadByte()
		println(b, f == io.EOF)
	}
}
`)
	checkProfiles(t, dir, `2 false 14
99 false
3 false 10
103 false
4 false 5
108 false
5 false 15
114 false
6 false 8
121 false
7 false 0
54 false
8 false 7
70 false
9 false 11
80 false
10 false 0
0 true
0 true 0
0 true
`)
}

func TestBufferedDiscardStalled(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import (
	"bufio"
	"io"
)

type Zero int

func (Zero) Read(p []byte) (int, error) { return 0, nil }

func main() {
	r := bufio.NewReaderSize(Zero(1), 16)
	n, e := r.Discard(7)
	println(n, e == io.ErrNoProgress)
}
`)
	checkProfiles(t, dir, "0 true\n")
}

func TestBufferedDiscardFinalRead(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import (
	"bufio"
	"io"
)

type Short int

func (Short) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, io.EOF
	}
	p[0] = 42
	return 1, io.EOF
}

func main() { r := bufio.NewReaderSize(Short(1), 16); n, e := r.Discard(7); println(n, e == io.EOF) }
`)
	checkProfiles(t, dir, "1 true\n")
}

func TestBufferedByteWrites(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import "bufio"

type Sink int

func (Sink) Write(p []byte) (int, error) {
	for _, b := range p {
		print(b, " ")
	}
	println()
	return len(p), nil
}

func main() {
	w := bufio.NewWriterSize(Sink(0), 3)
	for i := range 10 {
		e := w.WriteByte(byte(i + 1))
		if e != nil {
			return
		}
	}
	err := w.Flush()
	println(w.Buffered(), err == nil)
}
`)
	checkProfiles(t, dir, "1 2 3 \n4 5 6 \n7 8 9 \n10 \n0 true\n")
}

func TestBufferedByteShortWrite(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import (
	"bufio"
	"io"
)

type Sink int

func (Sink) Write(p []byte) (int, error) { return 0, nil }

func main() {
	w := bufio.NewWriterSize(Sink(0), 2)
	for i := range 4 {
		e := w.WriteByte(byte(i + 1))
		println(i, w.Buffered(), e == io.ErrShortWrite)
	}
}
`)
	checkProfiles(t, dir, "0 1 false\n1 2 false\n2 2 true\n3 2 true\n")
}

func TestBufferedAvailableView(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import (
	"bufio"
	"io"
)

func main() {
	w := bufio.NewWriter(io.Discard)
	e := w.WriteByte(1)
	p := w.AvailableBuffer()
	println(e == nil, len(p), cap(p))
}
`)
	checkProfiles(t, dir, "true 0 4095\n")
}

func TestBufferedByteTransfer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import (
	"bufio"
	"io"
	"strings"
)

func main() {
	r := bufio.NewReaderSize(strings.NewReader("a--b--c--"), 16)
	w := bufio.NewWriterSize(io.Discard, 2)
	for {
		b, e := r.ReadByte()
		if e == io.EOF {
			break
		}
		if e != nil {
			return
		}
		f := w.WriteByte(b)
		if f != nil {
			return
		}
		n, g := r.Discard(2)
		if g != nil || n != 2 {
			return
		}
	}
	err := w.Flush()
	println(err == nil)
}
`)
	checkProfiles(t, dir, "true\n")
}

// A window borrows the original storage even when it is returned
// alongside an error or through a capacity-limited intermediate slice.
func TestRecordBufferViews(t *testing.T) {
	dir := setup(t)
	write(t, dir, "stream/stream.go", `package stream
type Buffer struct {
	Data []byte
	Err error
}
func (b *Buffer) Take(n int) ([]byte, error) {
	e := b.Err
	b.Err = nil
	return b.Data[:n], e
}
func (b *Buffer) Window(n int) []byte {
	return b.Data[n:6:7][:2]
}`)
	write(t, dir, "main.go", `package main
import ("example.org/check/stream"; "io")
func main() {
	b:=stream.Buffer{Data:make([]byte,8),Err:io.EOF}
	p,e:=b.Take(4)
	p[2]=42
	println(len(p), e==io.EOF, b.Err==nil)
	q:=b.Window(2)
	println(q[0],len(q),cap(q))
}`)
	checkProfiles(t, dir, "4 true true\n42 2 5\n")
}

func TestBufferProofReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"widened", "i:=0;n:=len(p)-i;n++;i+=n;println(len(p[:i]))"},
		{"replaced", "i:=0;n:=len(p)-i;p=q;i+=n;println(len(p[:i]))"},
		{"current endpoint", "i:=0;n:=len(p)-i;i++;i+=n;println(len(p[:i]))"},
		{"replaced error", "i:=len(p);if e!=nil{f:=e;f=nil;if f==nil{p[i]=1}}"},
		{"replaced source", "i:=len(p);if e!=nil{f:=e;e=nil;if e==nil{p[i]=1};println(f!=nil)}"},
		{"ambiguous alias", "i:=len(p);if e!=nil{f:=e;if len(q)>0{f=nil};if f==nil{p[i]=1}}"},
		{"reversed prefix", "n:=len(p);m:=n+1;println(len(p[:n-m]))"},
		{"wrong bound", "n:=len(p);m:=0;println(len(q[:n-m]))"},
		{"overflow", "i:=int(-1<<63);n:=len(p)-i;println(len(p[:n]))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "io"
func use(p,q []byte,e error) {`+tc.body+`}

func main(){p:=make([]byte,4);q:=make([]byte,1);use(p,q,io.EOF)}`)
			rejectProfiles(t, dir)
		})
	}
}

// A second reslice must respect the intermediate capacity even when
// the underlying buffer would have room for the larger window.
func TestRecordBufferLimit(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Buffer struct { Data []byte; Err error }
func (b *Buffer) Window() []byte { return b.Data[:1:1][:2] }

func main(){ b:=Buffer{Data:make([]byte,4)}; v:=b.Window(); println(v[0]) }`)
	rejectProfiles(t, dir)
}

// A successful peek proves a nonempty result through the error test.
// The other paths return a shorter window, an empty window or nil.
func TestBufferedLookahead(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("bufio";"io";"strings")
func read(n int) {
	r:=bufio.NewReaderSize(strings.NewReader("hello"),16)
	p,err:=r.Peek(n)
	println(p==nil,len(p),cap(p),err==nil,err==io.EOF,err==bufio.ErrBufferFull,err==bufio.ErrNegativeCount)
}
func main(){
	read(-1);read(0);read(1);read(5);read(6);read(17)
	r:=bufio.NewReader(strings.NewReader("hello"))
	p,err:=r.Peek(1)
	if err==nil {println(p[0])}
}`)
	checkProfiles(t, dir, `true 0 0 false false false true
false 0 16 true false false false
false 1 16 true false false false
false 5 16 true false false false
false 5 16 false true false false
false 5 16 false false true false
104
`)
}

func TestBufferedWindowSlide(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("bufio";"io";"strings")
func main() {
	r:=bufio.NewReaderSize(strings.NewReader("0123456789abcdefghijklmnopqrstuvwxyz"),16)
	for range 9 {
		p,e:=r.Peek(13)
		if len(p)>0 {println(p[0])}
		n,f:=r.Discard(5)
		println(n,e==io.EOF,f==io.EOF)
	}
}`)
	checkProfiles(t, dir, `48
5 false false
53
5 false false
97
5 false false
102
5 false false
107
5 false false
112
5 true false
117
5 true false
122
1 true true
0 true true
`)
}

func TestBufferedWindowReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"reset error", "p,e:=r.Peek(1);e=nil;if e==nil{println(p[0])}"},
		{"empty success", "p,e:=r.Peek(0);if e==nil{println(p[0])}"},
		{"past end", "p,e:=r.Peek(1);if e==nil{println(p[1])}"},
		{"other error", "p,_:=r.Peek(1);var e error;if e==nil{println(p[0])}"},
		{"refill while borrowed", "p,_:=r.Peek(4);_,_=r.Discard(4);_,_=r.Peek(16);println(len(p))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import ("bufio";"strings")
func main(){r:=bufio.NewReaderSize(strings.NewReader(""),16);`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}

// The writer may advance its own header in the partial-copy loop.
// Discard the acknowledged bytes only after the write has finished.
func TestBufferedWindowForward(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("bufio";"strings";"io")
func main(){
 r:=bufio.NewReaderSize(strings.NewReader("0123456789abcdefghijklmnopqrstuvwxyz"),16)
 w:=bufio.NewWriterSize(io.Discard,8)
 for {
 p,e:=r.Peek(7)
 n,f:=w.Write(p)
 if f!=nil{return}
 k:=len(p);m,g:=r.Discard(n)
 println(k,n,m,g==nil)
 if e==io.EOF {break}
 }
 println(w.Flush()==nil)
}`)
	checkProfiles(t, dir, `7 7 7 true
7 7 7 true
7 7 7 true
7 7 7 true
7 7 7 true
1 1 1 true
true
`)
}

func TestBufferedFragments(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("bufio";"io";"strings")
func main(){
 r:=bufio.NewReaderSize(strings.NewReader("\nabc\n1234567890123456\nabc\x00xyz\nend"),16)
 for range 7 {
  part,err:=r.ReadSlice('\n')
  println(len(part),err==io.EOF,err==bufio.ErrBufferFull)
  if len(part)>0 {println(part[0],part[len(part)-1])}
 }
}`)
	checkProfiles(t, dir, `1 false false
10 10
4 false false
97 10
16 false true
49 54
1 false false
10 10
8 false false
97 10
3 true false
101 100
0 true false
`)
}
