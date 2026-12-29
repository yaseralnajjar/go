// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const splitLibrary = `package split
import "bufio"

type Decoder struct {
	Split bufio.SplitFunc
	Calls int
}
func (d *Decoder) Next(p []byte) (int, []byte, error) {
	d.Calls++
	return d.Split(p, true)
}

type Frame struct {
	Data []byte
	Err error
	Split bufio.SplitFunc
}
func (f *Frame) Next() (int, []byte, error) {
	return f.Split(f.Data, f.Err != nil)
}

type Counter struct {
	Count func([]byte) (int, error)
	N int
	Err error
}
func (c *Counter) Read(p []byte) {
	n, err := c.Count(p)
	c.N = n
	c.Err = err
}

func Apply(p []byte, f func([]byte, bool) (int, []byte, error)) (int, []byte, error) {
	return f(p, true)
}
func Forward(p []byte, f bufio.SplitFunc) (int, []byte, error) {
	return Apply(p, f)
}
func Pair(p []byte, f func([]byte) ([]byte, []byte)) ([]byte, []byte) {
	return f(p)
}
func View(p []byte, f func([]byte) []byte) []byte { return f(p) }
`

func TestCallbackViews(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"forward", `
d := split.Decoder{Split:bufio.ScanLines}
n, token, err := split.Forward(p, d.Split)
p[1] = 'W'
println(n, string(token), err == nil)`, "7  Word true\n"},
		{"method", `
d := &split.Decoder{Split:bufio.ScanWords}
n, token, err := d.Next(p)
p[1] = 'W'
println(n, string(token), err == nil, d.Calls)`, "6 Word true 1\n"},
		{"bound data", `
f := split.Frame{Split:bufio.ScanLines, Data:p}
n, token, err := f.Next()
println(n, string(token), err == nil)`, "7  word true\n"},
		{"error", `
c := split.Counter{Count:count}
c.Read(p)
println(c.N, c.Err == io.EOF)`, "11 true\n"},
		{"copy", `
var d split.Decoder
if len(p) > 0 { d.Split = bufio.ScanWords } else { d.Split = bufio.ScanWords }
f := d.Split
d.Split = bufio.ScanLines
_, a, e := f(p, true)
_, b, g := d.Split(p, true)
println(string(a), string(b), e == nil, g == nil)`, "word  word true true\n"},
		{"array", `
fs := [2]bufio.SplitFunc{bufio.ScanLines, bufio.ScanWords}
_, token, err := split.Forward(p, fs[1])
println(string(token), err == nil)`, "word true\n"},
		{"capture", `
calls := 0
q := split.View(p, func(b []byte) []byte { calls++; return b })
a, b := split.Pair(q, func(x []byte) ([]byte, []byte) { return x[:0], x })
p[1] = 'W'
println(calls, len(a), string(b))`, "1 0  Word\r\ntail\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "split/split.go", splitLibrary)
			var extra string
			if strings.Contains(tc.body, "bufio.") {
				extra = `import "bufio"`
			}
			write(t, dir, "main.go", `package main
import ("io";"example.org/check/split")
`+extra+`
func count(p []byte) (int,error) {return len(p),io.EOF}
func main() {
p := []byte(" word\r\ntail")
`+tc.body+"\n}")
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestCallbackViewReject(t *testing.T) {
	for _, tc := range []struct{ name, extra, body string }{
		{"different origins", "", `
q := []byte("other")
v := apply(p,func(x []byte) []byte { if len(x)>0 {return x};return q })
println(string(v))`},
		{"unset", "", `var d decoder; if len(p)>0 { d.f = first };println(string(d.f(p)))`},
		{"conflict", "", `var d decoder; if len(p)>0 { d.f = first } else { d.f = second };println(string(d.f(p)))`},
		{"defer", `func late(p []byte,f func([]byte) []byte) {defer f(p)}`, `late(p, first)`},
		{"async", `func launch(p []byte,f func([]byte) []byte) {go f(p)}`, `launch(p, first)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type decoder struct {f func([]byte) []byte}
func first(p []byte) []byte {return p}
func second(p []byte) []byte {return p[:0]}
func apply(p []byte,f func([]byte) []byte) []byte {return f(p)}
`+tc.extra+`
func main(){
p:=[]byte("data")
`+tc.body+"\n}")
			rejectProfiles(t, dir)
		})
	}
}
