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
		{"grow destination", "var s []byte;s=append(s,1);for range 2{v:=s[:];s=append(s,2);copy(v,s)}"},
		{"grow source", "var s []byte;s=append(s,1);for range 2{v:=s[:];s=append(s,2);copy(s,v)}"},
		{"clear after growth", "var s []byte;s=append(s,1);for range 2{v:=s[:];s=append(s,2);clear(v)}"},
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
