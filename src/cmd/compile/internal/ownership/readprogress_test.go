// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestImportedReadProgress(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"pointer", `s:=new(leaf.Cursor);s.N=2;n,e:=io.ReadFull(s,b);if n!=2||e!=io.ErrUnexpectedEOF||b[0]!=2||b[1]!=1{return}`},
		{"value", `n,e:=io.ReadFull(leaf.Source(42),b);if n!=3||e!=nil||b[2]!=42{return}`},
		{"slot", `var r io.Reader=leaf.Source(0);n,e:=io.ReadAtLeast(r,b,1);if n!=0||e!=io.EOF{return}`},
		{"copy", `n,e:=io.ReadAtLeast(leaf.Bytes(0),b,3);if n!=3||e!=nil||b[0]!='a'||b[1]!='b'||b[2]!='a'{return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/read.go", "package leaf\n"+readerMethods+`
type Bytes int
func(Bytes)Read(p []byte)(int,error){return copy(p,"ab"),nil}`)
			write(t, dir, "main.go", `package main
import("io";"example.org/check/leaf")
func main(){b:=make([]byte,3);`+tc.body+`;println("ok")}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRejectImportedReadProgress(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"negative", "return -1,nil"},
		{"unknown", "return int(r),nil"},
		{"assigned", "k:=copy(p,\"a\");k=-1;return k,nil"},
		{"capacity", "return cap(p),nil"},
		{"other return", "if len(p)==1{return 1,nil};return -1,nil"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/read.go", `package leaf
type R int
func(r R) Read(p []byte)(int,error){`+tc.body+`}`)
			write(t, dir, "main.go", `package main
import("io";"example.org/check/leaf")
func main(){b:=make([]byte,3);io.ReadFull(leaf.R(-1),b)}`)
			rejectProfiles(t, dir)
		})
	}
}

// These calls share the source declarations of io.ReadFull and
// io.ReadAtLeast. Both copies must use the right method and receiver,
// including the call that passes through both library functions.
func TestReadTemplateInstances(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/read.go", "package leaf\n"+readerMethods)
	write(t, dir, "main.go", `package main
import("io";"example.org/check/leaf")
type stamp int
func(s stamp)Read(p []byte)(int,error){return copy(p,"xy"),nil}
func main(){
	c:=new(leaf.Cursor);c.N=3
	var r io.Reader=c
	b:=make([]byte,3)
	for i:=range 3{
		n,e:=io.ReadFull(leaf.Source(42),b)
		if e!=nil||n!=3||b[2]!=42{return}
		n,e=io.ReadFull(r,b[:1])
		if e!=nil||n!=1||int(b[0])!=3-i{return}
		n,e=io.ReadFull(stamp(i),b)
		if n!=3||e!=nil||b[0]!='x'||b[1]!='y'||b[2]!='x'{return}
		n,e=io.ReadAtLeast(leaf.Other(1),b,1)
		if n!=0||e!=io.EOF{return}
	}
	n,e:=io.ReadFull(c,b)
	if e==io.EOF&&n==0{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRejectMixedReadInstances(t *testing.T) {
	for _, bad := range []string{
		`io.ReadFull(Bad(1),b)`,
		`var x io.Reader=Good(1);x=Bad(1);io.ReadFull(x,b)`,
		`var x io.Reader=Bad(1);x=Good(1);io.ReadFull(x,b)`,
		`f:=io.ReadFull;f(Good(1),b)`,
	} {
		t.Run(bad, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "io"
type Good int
type Bad int
func(Good)Read(p []byte)(int,error){return 1,nil}
func(Bad)Read(p []byte)(int,error){return -1,nil}
func main(){b:=make([]byte,3);io.ReadFull(Good(1),b);`+bad+`}`)
			rejectProfiles(t, dir)
		})
	}
}
