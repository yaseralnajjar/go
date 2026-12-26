// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestBufferedInputMixed(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import (
	"bufio"
	"io"
	"strings"
)

func main() {
	r := bufio.NewReaderSize(strings.NewReader("0123456789abcdefghijklmnopqrstuvwxy"), 16)
	p := make([]byte, 5)
	for {
		b, e := r.ReadByte()
		if e != nil {
			println(e == io.EOF)
			break
		}
		print(b, " ")
		n, f := r.Read(p)
		for _, v := range p[:n] {
			print(v, " ")
		}
		if f != nil {
			println(f == io.EOF)
			break
		}
	}
}`)
	checkProfiles(t, dir, "48 49 50 51 52 53 54 55 56 57 97 98 99 100 101 102 103 104 105 106 107 108 109 110 111 112 113 114 115 116 117 118 119 120 121 true\n")
}

func TestBufferedInputDirect(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import (
	"bufio"
	"io"
	"strings"
)

func main() {
	r := bufio.NewReaderSize(strings.NewReader("direct"), 16)
	p := make([]byte, 32)
	n, e := r.Read(p[:0])
	println(n, e == nil)
	m, f := r.Read(p)
	println(m, f == nil)
	k, g := r.Read(p)
	println(k, g == io.EOF)
}`)
	checkProfiles(t, dir, "0 true\n6 true\n0 true\n")
}

func TestBufferedInputNoProgress(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import (
	"bufio"
	"io"
)

type Source int

func (Source) Read(p []byte) (int, error) { return 0, nil }
func main() {
	r := bufio.NewReaderSize(Source(1), 16)
	b, e := r.ReadByte()
	println(b, e == io.ErrNoProgress)
}`)
	checkProfiles(t, dir, "0 true\n")
}

func TestBufferedInputDelayedEOF(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import (
	"bufio"
	"io"
)

type Source int

func (Source) Read(p []byte) (int, error) {
	if len(p) > 0 {
		p[0] = 99
		return 1, io.EOF
	}
	return 0, io.EOF
}
func main() {
	r := bufio.NewReaderSize(Source(1), 16)
	b, e := r.ReadByte()
	println(b, e == nil)
	x, f := r.ReadByte()
	println(x, f == io.EOF)
}`)
	checkProfiles(t, dir, "99 true\n0 true\n")
}

func TestBufferedInputNestedReturn(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import (
	"io"
	"strings"
)

type Stream struct {
	In  io.Reader
	N   int
	Buf []byte
}

func (b *Stream) Get() (int, error) {
	for i := 3; i > 0; i-- {
		for b.N == 0 {
			n, e := b.In.Read(b.Buf)
			b.N += n
			if e != nil {
				return n, e
			}
			if n > 0 {
				return n, nil
			}
		}
	}
	return -1, nil
}
func main() {
	s := Stream{In: strings.NewReader("abc"), Buf: make([]byte, 2)}
	n, e := s.Get()
	println(n, e == nil, s.N)
}`)
	checkProfiles(t, dir, "2 true 2\n")
}

func TestBufferedInputInvalidCount(t *testing.T) {
	dir := setup(t)
	for _, count := range []string{"-1", "len(p)+1"} {
		t.Run(count, func(t *testing.T) {
			write(t, dir, "main.go", `package main
import "bufio"
type Source int
func (Source) Read(p []byte)(int,error){return `+count+`,nil}
func main(){r:=bufio.NewReaderSize(Source(1),16);b,e:=r.ReadByte();println(b,e==nil)}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestCursorOrderReject(t *testing.T) {
	dir := setup(t)
	for _, tc := range []struct{ name, body string }{
		{"slice reassignment", "p=q; println(len(p[i:j]))"},
		{"tuple swap", "i,j=j,i; println(len(p[i:j]))"},
		{"advance twice", "n:=copy(p[i:j],q); i+=n; i+=n; println(len(p[i:j]))"},
		{"range assignment", "for i=range p{}; j=0; println(len(p[i:j]))"},
		{"loop exit", "for i<j{i++}; println(p[i])"},
		{"changed condition", "ok:=i<j; if ok{i=j}; ok=true; if ok{println(p[i])}"},
		{"mutated width", "n:=copy(p[i:j],q); n++; i+=n; println(len(p[i:j]))"},
		{"aliased bound", "a:=&j; *a=-1; println(len(p[i:j]))"},
		{"reachable panic", "if j>i{panic(\"nonempty\")}; println(len(p[i:j]))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", `package main
func consume(p,q []byte){
 i:=0
 j:=len(p)
 _=i
 _=j
 `+tc.body+`
}
func main(){p:=make([]byte,5);q:=make([]byte,4);consume(p,q)}`)
			rejectProfiles(t, dir)
		})
	}
}

// The remainder of the first multibyte rune arrives after a refill.
// An invalid byte and a truncated rune each consume exactly one byte.
func TestBufferedRuneStream(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("bufio";"strings";"io")
func main() {
	r := bufio.NewReaderSize(strings.NewReader("123456789012345🔥a\xff\xce"), 16)
	for {
		v, n, err := r.ReadRune()
		if err != nil {
			println(n, err == io.EOF)
			break
		}
		print(v, "/", n, " ")
	}
}`)
	checkProfiles(t, dir, "49/1 50/1 51/1 52/1 53/1 54/1 55/1 56/1 57/1 48/1 49/1 50/1 51/1 52/1 53/1 128293/4 97/1 65533/1 65533/1 0 true\n")
}

func TestBufferedLine(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"split", "123456789012345\\r\\n", "123456789012345 true false false\n"},
		{"crlf", "abc\\r\\n", "abc false false false\n"},
		{"lf", "ab\\n", "ab false false false\n"},
		{"empty", "\\n", " false false false\n"},
		{"partial", "tail", "tail false false false\n"},
		{"eof", "", " false true true\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import ("bufio";"strings";"io")
func main() {
	r := bufio.NewReaderSize(strings.NewReader("`+tc.input+`"), 16)
	line, more, err := r.ReadLine()
	println(string(line), more, line == nil, err == io.EOF)
}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}
