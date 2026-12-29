// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// Check both the byte sequence and the boundaries observed by Write.
// The second and third calls must drain pending bytes before continuing.
func TestBufferedOutput(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import "bufio"

type Output int

func (o Output) Write(p []byte) (int, error) {
	print("[")
	for _, c := range p {
		print(c, ",")
	}
	print("]")
	return len(p), nil
}
func main() {
	w := bufio.NewWriterSize(Output(1), 4)
	a := []byte("abc")
	b := []byte("def")
	c := []byte("ghijk")
	x, e := w.Write(a)
	y, f := w.Write(b)
	z, g := w.Write(c)
	err := w.Flush()
	println(x, y, z, w.Buffered(), e == nil, f == nil, g == nil, err == nil)
}`)
	checkProfiles(t, dir, "[97,98,99,100,][101,102,103,104,][105,106,107,]3 3 5 0 true true true true\n")
}

// A short transfer moves the unconsumed suffix down in the same
// allocation. The next Flush must return the saved error without
// calling the underlying writer again.
func TestBufferedShortWrite(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import (
	"bufio"
	"io"
)

type Limit struct{}

func (l Limit) Write(p []byte) (int, error) {
	if len(p) > 1 {
		println(p[0], len(p))
		return 1, io.ErrShortWrite
	}
	return len(p), nil
}
func main() {
	w := bufio.NewWriterSize(Limit{}, 4)
	data := []byte("abcd")
	n, e := w.Write(data)
	println(w.Buffered(), n, e == nil)
	err := w.Flush()
	println(err == io.ErrShortWrite, w.Buffered())
	err = w.Flush()
	println(err == io.ErrShortWrite, w.Buffered())
}`)
	checkProfiles(t, dir, "4 4 true\n97 4\ntrue 3\ntrue 3\n")
}

func TestBufferedInvalidCount(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bufio"
type Output int
func (Output) Write(p []byte)(int,error) {
    if len(p) < 2 {return 2,nil}
    return len(p),nil
}
func main(){
    w:=bufio.NewWriterSize(Output(1),1)
    p:=make([]byte,4)
    n,err:=w.Write(p)
    println(n,err==nil)
}`)
	rejectProfiles(t, dir)
}

func TestBufferIntervals(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

func take(p []byte) (int, error) { return len(p), nil }
func consume(p, src []byte) {
	i := 0
	n := copy(p[i:], src)
	i += n
	used, e := take(p[:i])
	if e != nil {
		return
	}
	copy(p[:i-used], p[used:i])
	i -= used
	println(n, i, len(p[i:]))
}
func main() { s := make([]byte, 4); p := make([]byte, 7); consume(p, s) }`)
	checkProfiles(t, dir, "4 0 7\n")
}

func TestBufferIntervalReject(t *testing.T) {
	dir := setup(t)
	for _, tc := range []struct{ name, body string }{
		{"stale offset", "i++; i+=n; println(len(p[i:]))"},
		{"wrong suffix", "i+=n; m:=copy(p[:],src);i+=m;println(len(p[:i]))"},
		{"replaced prefix", "i+=n; m,_:=take(p[:i]);i=0;println(len(p[:i-m]))"},
		{"replaced count", "i+=n; m,_:=take(p[:i]);m++;i-=m;println(len(p[:i]))"},
		{"other header", "i+=n; m,_:=take(src);i=i-m;println(len(p[i:]))"},
		{"wrong direction", "i+=n; m,_:=take(p[:i]);println(len(p[:m-i]))"},
		{"negative result", "i+=n; m,_:=signed(p[:i]);println(len(p[:i-m]))"},
		{"stale declaration", "i+=n; p=p[:0];println(len(p[i:]))"},
		{"strict access", "i+=n; m,_:=take(p[:i]);i-=m;println(p[i])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", `package main
import "io"
func take(p []byte)(int,error){if len(p)>1{return 1,nil};return len(p),nil}
func signed(p []byte)(int,error){if len(p)==0{return -1,io.EOF};return len(p),nil}
func consume(p,src []byte){
 i:=0
 n:=copy(p[i:],src)
 _=n
 `+tc.body+`
}
func main(){s:=make([]byte,4);p:=make([]byte,7);consume(p,s)}`)
			rejectProfiles(t, dir)
		})
	}
}
