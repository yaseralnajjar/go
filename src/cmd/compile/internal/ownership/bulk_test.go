// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestBulkSlices(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Move[T ~byte](dst, src []T) int { return copy(dst,src) }
func Zero(dst []byte) {clear(dst)}
func Read(a,b []byte)int{var x [8]byte; return copy(x[:],a)+copy(x[:],b)}
func New()[]byte{return make([]byte,8193)}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type pair struct{x,y int}
func test()bool{
	var a [12]byte
	s:=make([]byte,6)
	if copy(s,"abcdefg")!=6 || copy(s,s)!=6 || copy(s[1:],s)!=5 || s[5]!='e'{return false}
	copy(s,s[2:])
	if s[0]!='b'||s[3]!='e'||s[4]!='d'{return false}
	clear(s[1:3])
	if s[0]!='b'||s[1]!=0||s[2]!=0||s[3]!='e'{return false}
	if copy(a[:],s)!=6||leaf.Move(a[6:],a[:6:6])!=6||a[9]!='e'{return false}
	if leaf.Read(a[:],a[:])!=16{return false}
	var empty []byte
	clear(empty)
	if copy(empty,s)!=0||copy(s,empty)!=0||copy(s,"")!=0||copy(s,[]byte(nil))!=0{return false}
	if copy(s,[]byte{11,22,33})!=3 || s[2]!=33||s[3]!='e'{return false}
	v:=s[1:4]
	clear(v)
	copy(v,"AB")
	if s[1]!='A'||s[2]!='B'||s[3]!=0{return false}
	var p,q [2]pair
	p[1].x=44
	if copy(q[:],p[:])!=2 || q[1].x!=44{return false}
	clear(q[:])
	return q[1].x==0
}
func snapshot(x string)bool{
	s:=x+x
	a:=leaf.New()
	if len(s)<1||len(a)<6{return false}
	if copy(a,s[1:])!=5||a[4]!='c'{return false}
	leaf.Zero(a)
	if copy(a,s)!=6||a[5]!='c'{return false}
	clear(a)
	return a[0]==0 && a[5]==0
}
func grow()bool{
	var s []int
	for i:=range 128{s=append(s,i)}
	clear(s)
	s=append(s,123)
	if copy(s,s[1:])!=128{return false}
	for i,v:=range s{if i<127&&v!=0||i>=127&&v!=123{return false}}
	return true
}
func main(){if test()&&snapshot("abc")&&grow(){println("pass")}}`)
	checkProfiles(t, dir, "pass\n")
}

func TestBulkWorker(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func zero(x []byte){clear(x)}
func worker(c chan int){
	a:=make([]byte,8193)
	n:=copy(a,"Hello")
	zero(a)
	c<-n+int(a[0])
}
func main(){c:=make(chan int);go worker(c);if <-c==5{println("pass")}}`)
	checkProfiles(t, dir, "pass\n")
}

func TestBulkConflicts(t *testing.T) {
	const pre = `package main
func write(s []byte) {copy(s,"a")}
func wrap(a,b []byte)int{write(a);return len(b)}
func reset(a,b []byte){v:=a[:];clear(v)}
func main(){`
	for _, tc := range []struct{ name, body string }{
		{"write", "var a [8]byte;_=wrap(a[:],a[:])"},
		{"view", "var a [8]byte;reset(a[:],a[:])"},
		{"copy pointers", "var a [2]*int; copy(a[:],a[:])"},
		{"clear pointers", "var a [2]*int; clear(a[:])"},
		{"copy strings", "var a [2]string;copy(a[:],a[:])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", pre+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v\n%s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected rejection: %v\n%s", err, out)
			}
		})
	}
}

// The converted header is invisible to these two builtins. The input
// expression must still run once, in order, even for an empty copy.
func TestBulkStringBytes(t *testing.T) {
	for _, tc := range []struct{ name, decl, body, want string }{
		{"named", "", `type text string;type data []byte;var b data;s:=text("abc");b=append(b,data(s)...);n:=copy(b,data("123"));if len(b)==3{println(n,b[1])}`, "3 50"},
		{"empty", "", `p:=append([]byte(nil),[]byte("")...);q:=append([]byte{},[]byte("")...);println(p==nil,q==nil)`, "true false"},
		{"snapshot", `import "strings"`, `s:=strings.Repeat("abc",40);var b []byte;b=append(b,[]byte(s)...);if len(s)<1{return};n:=copy(b,[]byte(s[1:]));if len(b)==120{println(n,b[0],len(b),s[0])}`, "119 98 120 97"},
		{"order", `func low()int{println("low");return 1}
func text()string{println("text");return "abc"}`, `var a [4]byte;n:=copy(a[low()&1:],[]byte(text()));println(n,a[1]);var b []byte;m:=copy(b,[]byte(text()));b=append(b,[]byte(text())...);println(m,len(b))`, "low\ntext\n3 97\ntext\ntext\n0 3"},
		{"retain", "", `var b []byte;b=append(b,[]byte("abc")...);p:=b;b=append(b,[]byte("0123456789")...);b[0]=65;println(string(p))`, "abc"},
		{"recovery", `func run(s string,i int){
 defer func(){if recover()!=nil{println("panic")}}()
 var b []byte
 b=append(b,[]byte(s[i:])...)
 println(string(b))
}`, `run("abc",1);run("abc",4)`, "bc\npanic"},
		{"writer", `import ("bytes";"io")
func send(w io.Writer,p []byte)(int,error){return w.Write(p)}`, `var b bytes.Buffer;n,e:=send(&b,[]byte("a\x00\xff"));v:=b.String();if v=="a\x00\xff"{println(n,e==nil)}`, "3 true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.decl+"\nfunc main(){"+tc.body+"}")
			checkProfiles(t, dir, tc.want+"\n")
		})
	}
}

// A conversion consumed by spread append is not a saved snapshot.
// Check overlap both when growth is necessary and with capacity to spare.
func TestAppendStringView(t *testing.T) {
	for _, tc := range []struct{ name, decl, body, want string }{
		{"same slice", "", "s:=[]byte{65,66,67};s=append(s,string(s)...);println(string(s))", "ABCABC"},
		{"subslice", "", "s:=[]byte{65,66,67};s=append(s,string(s[1:])...);println(string(s))", "ABCBC"},
		{"in place", "", `s:=make([]byte,4,8);copy(s,"abcd");s=append(s,string(s[1:])...);println(string(s))`, "abcdbcd"},
		{"named", "", "type from []byte;type to []byte;var d to;s:=from{65,66};d=append(d,string(s)...);println(string(d))", "AB"},
		{"nil", "", "var s,d []byte;d=append(d,string(s)...);println(d==nil)", "true"},
		{"saved", "", "s:=[]byte{65,66,67};saved:=string(s);var d []byte;d=append(d,string(s)...);s[0]=68;println(saved);println(string(d));println(string(s))", "ABC\nABC\nDBC"},
		{"round trip", "", "s:=[]byte{65,66,67};var d []byte;d=append(d,[]byte(string(s))...);println(string(d))", "ABC"},
		{"recovery", `func run(i int){
    defer func(){if recover()!=nil{println("panic")}}()
    s:=[]byte{65,66,67}
    var d []byte
    d=append(d,string(s[i:])...)
    println(string(d))
  }`, "run(1);run(4)", "BC\npanic"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.decl+"\nfunc main(){"+tc.body+"}")
			checkProfiles(t, dir, tc.want+"\n")
		})
	}
}
