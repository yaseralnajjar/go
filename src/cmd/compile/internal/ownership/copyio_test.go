// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"internal/testenv"
	"path/filepath"
	"testing"
)

// Exercise the ordinary loop with positive and zero reads, delayed EOF,
// data with a final error, short writes and invalid counts. Compare the
// number of calls as well as the result and the bytes seen by the sink.
func TestCopyIO(t *testing.T) {
	dir := setup(t)
	write(t, dir, "stream/stream.go", `package stream
import "io"
type Source struct{Mode,Calls int}
type Sink struct{Mode,Calls,Sum int}
func (x *Source) Read(b []byte)(int,error){
	x.Calls++
	if len(b)!=32768 || cap(b)!=32768{return 0,io.ErrShortBuffer}
	if x.Calls==1{return 0,nil}
	if x.Calls>3 || x.Mode==0{return 0,io.EOF}
	if x.Mode==1{return 0,io.ErrClosedPipe}
	if len(b)==0{return 0,io.ErrShortBuffer}
	b[0]=byte(x.Calls)
	if x.Mode==2{return 1,io.ErrClosedPipe}
	if x.Mode==3{return 1,io.EOF}
	if x.Mode==4{return len(b),nil}
	return 1,nil
}
func (x *Sink) Write(b []byte)(int,error){
	x.Calls++
	if len(b)>0{x.Sum+=int(b[0])}
	if x.Mode==0{return 0,nil}
	if x.Mode==1{return -1,nil}
	if x.Mode==2{return len(b)+1,nil}
	if x.Mode==3{return len(b)+1,io.ErrNoProgress}
	if x.Mode==4{return 0,io.ErrNoProgress}
	if x.Mode==5{return len(b),io.ErrNoProgress}
	if x.Mode==6 && x.Calls==2{return 0,io.ErrNoProgress}
	return len(b),nil
}`)
	write(t, dir, "bridge/bridge.go", `package bridge
import "io"
func Run(w io.Writer,r io.Reader)(int64,error){return io.Copy(w,r)}`)
	write(t, dir, "main.go", `package main
import("io";"example.org/check/stream";"example.org/check/bridge")
func run(i,j int){
	var r stream.Source
	var w stream.Sink
	r.Mode=i
	w.Mode=j
	src:=&r
	dst:=&w
	n,e:=bridge.Run(dst,src)
	println(n,e==nil,e==io.ErrClosedPipe,e==io.ErrNoProgress,e==io.ErrShortWrite,r.Calls,w.Calls,w.Sum)
	if e!=nil {println(e.Error())}
}
func main(){for i:=range 6{for j:=range 8{run(i,j)}}}`)
	if out, err := build(t, dir); err != nil {
		t.Fatalf("baseline: %v %s", err, out)
	}
	want, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
	if err != nil || bytes.Count(want, []byte("\n")) < 48 {
		t.Fatalf("baseline: %v %q", err, want)
	}
	checkProfiles(t, dir, string(want))
}

func TestCopyIOReject(t *testing.T) {
	for _, tc := range []struct{ name, read string }{
		{"negative", "return -1,io.EOF"},
		{"too large", "return len(b)+1,io.EOF"},
		{"wrong header", "b=make([]byte,100000);return len(b),io.EOF"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "stream/stream.go", `package stream
import "io"
type Source int
type Sink int
func(Source)Read(b []byte)(int,error){`+tc.read+`}
func(Sink)Write(b []byte)(int,error){return len(b),nil}
`)
			write(t, dir, "main.go", `package main
import ("io";"example.org/check/stream")
func main(){n,e:=io.Copy(stream.Sink(0),stream.Source(1));println(n,e==nil)}`)
			rejectProfiles(t, dir)
		})
	}
}

// Either endpoint may short-circuit the copy. WriterTo takes precedence
// over ReaderFrom, including when the selected method returns an error.
func TestCopyIOFast(t *testing.T) {
	const defs = `
import "io"
type Source int
type Plain int
type Sink int
type Alternate int
func (Source) Read(b []byte)(int,error){return 0,io.ErrShortBuffer}
func (Plain) Read(b []byte)(int,error){return 0,io.EOF}
func (Source) WriteTo(w io.Writer)(int64,error){
	b:=make([]byte,3)
	b[0]=42
	n,e:=w.Write(b)
	return int64(n),e
}
func (Sink) Write(b []byte)(int,error){
	if len(b)>0 && b[0]==42{return 2,io.ErrShortWrite}
	return 0,io.ErrNoProgress
}
func (Alternate) Write(b []byte)(int,error){return len(b),nil}
func (Sink) ReadFrom(r io.Reader)(int64,error){
	b:=make([]byte,1)
	n,e:=r.Read(b)
	if e==io.EOF{return 47,nil}
	return int64(n),e
}
`
	const body = `
func main(){
	n,e:=io.Copy(Sink(0),Source(0))
	m,f:=io.Copy(Sink(0),Plain(0))
	q,g:=io.Copy(Alternate(0),Source(0))
	println(n,e==io.ErrShortWrite,m,f==nil,q,g==nil)
}
`
	for _, mode := range []string{"local", "imported"} {
		t.Run(mode, func(t *testing.T) {
			dir := setup(t)
			if mode == "local" {
				write(t, dir, "main.go", "package main\n"+defs+body)
			} else {
				write(t, dir, "stream/stream.go", "package stream\n"+defs)
				write(t, dir, "main.go", `package main
import ("io";. "example.org/check/stream")
`+body)
			}
			checkProfiles(t, dir, "2 true 47 true 3 true\n")
		})
	}
}

func TestCopyIOReceivers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "stream/stream.go", `package stream
import "io"
type Source struct{Calls int}
type Sink struct{Calls int}
func (s *Source) Read(b []byte)(int,error){s.Calls+=100;return 0,io.EOF}
func (s *Source) WriteTo(w io.Writer)(int64,error){
	s.Calls++
	b:=make([]byte,3)
	n,e:=w.Write(b)
	return int64(n),e
}
func (s *Sink) ReadFrom(r io.Reader)(int64,error){s.Calls+=100;return 0,io.ErrNoProgress}
func (s *Sink) Write(b []byte)(int,error){s.Calls++;return len(b),nil}
`)
	write(t, dir, "main.go", `package main
import ("io";"example.org/check/stream")
func main(){
	var r stream.Source
	var w stream.Sink
	src:=&r
	dst:=&w
	n,e:=io.Copy(dst,src)
	m,f:=io.Copy(dst,src)
	println(n,e==nil,m,f==nil,r.Calls,w.Calls)
}`)
	checkProfiles(t, dir, "3 true 3 true 2 2\n")
}

func TestCopyIOFastReject(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"store", "var saved io.Writer", "saved=w;return 0,nil"},
		{"capture", "", "f:=func(){b:=make([]byte,4);w.Write(b)};f();return 0,nil"},
		{"delayed", "", "b:=make([]byte,3);defer w.Write(b);return 0,nil"},
		{"go", "", "b:=make([]byte,3);go w.Write(b);return 0,nil"},
		{"reassignment", "", "w=Sink(1);return 0,nil"},
		{"recursion", "", "return io.Copy(w,x)"},
		{"writer bounds", "", "b:=make([]byte,0);n,e:=w.Write(b);return int64(n),e"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "io"
type Source int
type Sink int
func (Source) Read(b []byte)(int,error){return 0,io.EOF}
func (Sink) Write(b []byte)(int,error){return int(b[0]),nil}
`+tc.decl+`
func (x Source) WriteTo(w io.Writer)(int64,error){`+tc.body+`}
func main(){n,e:=io.Copy(Sink(0),Source(0));println(n,e==nil)}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestDirectWriterTo(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "io"
type source struct { calls int }
type sink int
func (s *source) Read(p []byte)(int,error){return 0,io.EOF}
func (s *source) WriteTo(w io.Writer)(int64,error){
	s.calls++
	n,e:=io.WriteString(w,"abc")
	return int64(n),e
}
func (sink) Write(b []byte)(int,error){return len(b),io.ErrClosedPipe}
func (sink) WriteString(s string)(int,error){return len(s),nil}
func main(){
	var r source
	x:=&r
	a,e:=x.WriteTo(sink(1))
	b,f:=io.Copy(sink(1),x)
	c,g:=(*source).WriteTo(x,sink(1))
	println(a,e==nil,b,f==nil,c,g==nil,r.calls)
}`)
	checkProfiles(t, dir, "3 true 3 true 3 true 3\n")
}

// No package in the main import list mentions WriteString at the call
// site. The method comes from a different package than WriteTo, and
// Copy is only referenced by an intermediate package. The oldest
// forwarding body also has to survive several export/import cycles.
func TestIndirectWriterTo(t *testing.T) {
	dir := setup(t)
	write(t, dir, "input/input.go", `package input
import "io"
type Source int
func (Source) Read(b []byte)(int,error){return 0,io.EOF}
func (Source) WriteTo(w io.Writer)(int64,error){
	n,e:=io.WriteString(w,"xyz")
	return int64(n),e
}`)
	write(t, dir, "output/output.go", `package output
import "io"
type Sink int
func (Sink) Write(b []byte)(int,error){return 0,io.ErrShortWrite}
func (Sink) WriteString(s string)(int,error){return len(s),nil}`)
	write(t, dir, "bridge/bridge.go", `package bridge
import "io"
func Send(w io.Writer,r io.Reader)(int64,error){return io.Copy(w,r)}`)
	prev := "bridge"
	for _, name := range []string{"relay", "service"} {
		write(t, dir, name+"/"+name+".go", "package "+name+`
import ("io";"example.org/check/`+prev+`")
func Send(w io.Writer,r io.Reader)(int64,error){return `+prev+`.Send(w,r)}`)
		prev = name
	}
	write(t, dir, "main.go", `package main
import("example.org/check/service";"example.org/check/input";"example.org/check/output")
func main(){n,e:=service.Send(output.Sink(0),input.Source(0));println(n,e==nil)}`)
	checkProfiles(t, dir, "3 true\n")
}
