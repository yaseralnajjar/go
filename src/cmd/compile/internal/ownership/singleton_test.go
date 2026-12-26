// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestStatelessInterface(t *testing.T) {
	// Both packages use the same private type name. The declaring
	// package must survive relocation through the bridge's template.
	dir := setup(t)
	for _, pkg := range []string{"a", "b"} {
		write(t, dir, pkg+"/writer.go", "package "+pkg+`
import "io"
var Sink io.Writer = private{}
type private struct{}
func (private) Write(p []byte)(int,error){return len(p),nil}
func (private) WriteString(s string)(int,error){return `+map[string]string{"a": "11", "b": "22"}[pkg]+`,io.ErrClosedPipe}`)
	}
	write(t, dir, "bridge/bridge.go", `package bridge
import("io";"example.org/check/a")
func Relay(w io.Writer)(int,error){
 n,e:=io.WriteString(a.Sink,"discard")
 if n!=11||e!=io.ErrClosedPipe{return 0,io.ErrShortWrite}
 return io.WriteString(w,"pass")
}`)
	write(t, dir, "main.go", `package main
import("io";"example.org/check/b";"example.org/check/bridge")
type local struct{}
var sink io.Writer = local{}
func(local) Write(p []byte)(int,error){return len(p),nil}
func main(){
 n,e:=bridge.Relay(b.Sink)
 println(n,e==io.ErrClosedPipe)
 x:=sink
 m,f:=io.WriteString(x,"abc")
 println(m,f==nil)
}`)
	checkProfiles(t, dir, "22 true\n3 true\n")
}

func TestDiscard(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "io"
type src struct{ calls int }
func(r *src) Read(b []byte)(int,error){
 r.calls++
 if len(b)!=8192||cap(b)!=8192{return 0,io.ErrShortBuffer}
 if r.calls==1{return 0,nil}
 if r.calls==2{return len(b),nil}
 if r.calls==3{return 2,io.ErrClosedPipe}
 return 1,io.EOF
}
type fast int
func(fast) Read(b []byte)(int,error){return 0,io.ErrShortBuffer}
func(fast) WriteTo(w io.Writer)(int64,error){
 n,e:=io.WriteString(w,"first")
 return int64(n),e
}
func main(){
 d:=io.Discard
 b:=make([]byte,4)
 b[0]=72
 n,e:=d.Write(b)
 println(n,e==nil)
 m,f:=io.Discard.Write(b[:0])
 println(m,f==nil)
 k,g:=io.WriteString(d,"a\x00b")
 println(k,g==nil)
 var r src
 p:=&r
 x,err:=io.CopyBuffer(io.Discard,p,b)
 println(x,err==io.ErrClosedPipe,r.calls,b[0])
 y,h:=io.Copy(d,p)
 println(y,h==nil,r.calls)
 z,j:=io.Copy(io.Discard,fast(0))
 println(z,j==nil)
}`)
	checkProfiles(t, dir, "4 true\n0 true\n3 true\n8194 true 3 72\n1 true 4\n5 true\n")
}

func TestStatelessInterfaceReject(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"overwrite", "", "io.Discard = other{}"},
		{"multiple assignment", "", "io.Discard,_ = other{},1"},
		{"address", "", "p:=&io.Discard;*p=other{}"},
		{"method value", "", "f:=io.Discard.Write; n,e:=f(nil);println(n,e==nil)"},
		{"init", "func init(){io.Discard = other{}}", ""},
		{"local init", "var w io.Writer=other{};func init(){w=nil}", "n,e:=w.Write(nil);println(n,e==nil)"},
		{"state", "type full struct{x int};func(f full) Write(p []byte)(int,error){return f.x,nil};var w io.Writer=full{1}", "n,e:=w.Write(nil);println(n,e==nil)"},
		{"pointer", "var w io.Writer=&other{}", "n,e:=w.Write(nil);println(n,e==nil)"},
		{"factory", "func makeOther()other{println(1);return other{}};var w io.Writer=makeOther()", "n,e:=w.Write(nil);println(n,e==nil)"},
		{"before initialization", `var x=early()
func early()int{var v call=caller{};return v.F()}
type call interface{F()int}
type caller struct{}
func(caller)F()int{n,_:=w.Write(nil);return n}
var w io.Writer=other{}`, "println(x)"},
		{"empty scratch", "type source int; func(source)Read(b []byte)(int,error){return 0,io.EOF}", "b:=make([]byte,0);n,e:=io.CopyBuffer(io.Discard,source(0),b);println(n,e==nil)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "io"
type other struct{}
func(other)Write(b []byte)(int,error){return len(b),nil}
`+tc.decl+"\nfunc main(){"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}
