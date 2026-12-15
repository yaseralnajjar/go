// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// The concrete method selectors occur only inside io.WriteString.
// Method reachability must cross both packages. A matching name with
// the wrong signature must still use Write, including for empty input.
func TestOptionalWriter(t *testing.T) {
	dir := setup(t)
	write(t, dir, "sink/sink.go", `package sink
import "io"
type Fast int
type Plain int
func (Fast) Write(p []byte)(int,error){return 0,io.ErrShortWrite}
func (Fast) WriteString(s string)(int,error){
	if s=="a\x00\xff"{return len(s),nil}
	return 0,io.ErrClosedPipe
}
func (Plain) WriteString(s []byte)(int,error){return 0,io.ErrNoProgress}
func (Plain) Write(p []byte)(int,error){
	if p==nil{return 0,io.ErrClosedPipe}
	if len(p)>0{p[0]='z'}
	return len(p),io.EOF
}`)
	write(t, dir, "bridge/bridge.go", `package bridge
import "io"
func Write(w io.Writer,s string)(int,error){return io.WriteString(w,s)}`)
	write(t, dir, "main.go", `package main
import (
	"io"
	"strings"
	"example.org/check/bridge"
	"example.org/check/sink"
)
func main(){
	s:=strings.Clone("a\x00\xff")
	n,e:=bridge.Write(sink.Fast(0),s)
	m,f:=bridge.Write(sink.Plain(0),s)
	println(n,e==nil,m,f==io.EOF,s=="a\x00\xff")
	i,g:=bridge.Write(sink.Fast(0),"")
	j,h:=bridge.Write(sink.Plain(0),"")
	println(i,g==io.ErrClosedPipe,j,h==io.EOF)
}`)
	checkProfiles(t, dir, "3 true 3 true true\n0 true 0 true\n")
}

func TestOptionalMethod(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type slow interface{Value(int)int}
type fast interface{Twice(int)int}
func apply(x slow,n int)int{
	if y,ok:=x.(fast);ok{return y.Twice(n)}
	return x.Value(n)
}
type first int
type second int
func (x first) Value(n int)int{return int(x)-n}
func (x first) Twice(n int)int{return int(x)+2*n}
func (x second) Value(n int)int{return int(x)+n}
func main(){println(apply(first(5),3),apply(second(5),3))}`)
	checkProfiles(t, dir, "11 8\n")
}

func TestOptionalWriterPointer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "io"
type writer struct{calls int}
func (w *writer) Write(p []byte)(int,error){w.calls+=10;return len(p),nil}
func (w *writer) WriteString(s string)(int,error){w.calls++;return len(s),nil}
func main(){
	var w writer
	p:=&w
	n,e:=io.WriteString(p,"hello")
	println(n,e==nil,w.calls)
}`)
	checkProfiles(t, dir, "5 true 1\n")
}

func TestOptionalWriterReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"capacity", "return cap(p),nil"},
		{"alias", "saved=p;return len(p),nil"},
		{"capture", "go func(){println(len(p))}();return len(p),nil"},
		{"unbounded", "p[1]=0;return len(p),nil"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			global := ""
			if tc.name == "alias" {
				global = "var saved []byte"
			}
			write(t, dir, "sink/sink.go", `package sink
type Sink int
`+global+`
func (Sink) Write(p []byte)(int,error){`+tc.body+"}")
			write(t, dir, "main.go", `package main
import("io";"example.org/check/sink")
func main(){n,e:=io.WriteString(sink.Sink(0),"x");println(n,e==nil)}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestOptionalMethodReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"retained", "if y,ok:=x.(fast);ok{saved=y;return y.Twice(n)}"},
		{"unchecked", "y:=x.(fast);return y.Twice(n)"},
		{"extra call", "if y,ok:=x.(fast);ok{return y.Twice(y.Twice(n))}"},
		{"substituted guard", "if y,ok:=x.(fast);!ok{return y.Twice(n)}"},
		{"guard reassignment", "if y,ok:=x.(fast);ok{y=first(1);return y.Twice(n)}"},
		{"saved method", "if y,ok:=x.(fast);ok{f:=y.Twice;return f(n)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			global := ""
			if tc.name == "retained" {
				global = "var saved fast"
			}
			write(t, dir, "main.go", `package main
type slow interface{Value(int)int}
type fast interface{Twice(int)int}
type first int
func (x first) Value(n int)int{return int(x)-n}
func (x first) Twice(n int)int{return int(x)+2*n}
`+global+`
func apply(x slow,n int)int{
	`+tc.body+`
	return x.Value(n)
}
func main(){println(apply(first(5),3))}`)
			rejectProfiles(t, dir)
		})
	}
}
