// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const intervalLibrary = `package edit
func Cut(s []byte, i,j int) []byte {
 _=s[i:j:len(s)]
 old:=len(s)
 s=append(s[:i],s[j:]...)
 clear(s[len(s):old])
 return s
}
func Wrap(j int,s []byte,i int) []byte {return Cut(s,i,j)}`

func TestOrderedWindows(t *testing.T) {
	dir := setup(t)
	write(t, dir, "edit/edit.go", intervalLibrary)
	write(t, dir, "main.go", `package main
import (
 "example.org/check/edit"
 "slices"
)
func guarded(s []byte,i,j int){
 if i>=0 && i<=j && j<=len(s) {
  old:=s
  s=edit.Wrap(j,s,i)
  println(len(s),cap(s),s==nil)
  for _,x:=range old{println(x)}
 }
}
func main(){
 guarded([]byte{1,2,3,4,5},1,3)
 guarded(nil,0,0)
 data:=[]int{9,8,7,6,5,4}
 old:=data
 data=slices.Delete(data,1,2)
 println(len(data),cap(data),old[1],old[4],old[5])
 v:=slices.Delete(data,0,len(data))
 println(len(v),cap(v),v==nil,old[0],old[4])
 s:=[]byte{1,2,3}
 empty:=slices.Delete(s,2,2)
 println(len(empty),s[2])
}`)
	checkProfiles(t, dir, "3 5 false\n1\n4\n5\n0\n0\n0 0 true\n5 6 7 4 0\n0 6 false 0 0\n3 3\n")
}

func TestOrderedWindowCallReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"negative", "v:=edit.Cut(s,-1,2)"},
		{"reversed", "v:=edit.Wrap(1,s,2)"},
		{"spare capacity", "v:=edit.Cut(s,1,6)"},
		{"short projection", "v:=edit.Cut(s[:2],1,3)"},
		{"large", "v:=edit.Cut(s,0,1<<63-1)"},
		{"rebound", "s=edit.Cut(s,0,2);v:=edit.Cut(s,0,4)"},
		{"indirect", "f:=edit.Cut;v:=f(s,1,6)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "edit/edit.go", intervalLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/edit"
func main(){s:=make([]byte,4,8);`+tc.body+`;println(len(v))}`)
			rejectProfilesWith(t, dir, "slice interval")
		})
	}
}

func TestOrderedWindowBodyReject(t *testing.T) {
	const check = "_=s[i:j:len(s)];"
	const edit = "s=append(s[:i],s[j:]...)"
	for _, tc := range []struct{ name, body string }{
		{"capacity", "_=s[i:j];" + edit},
		{"reverse", check + "s=append(s[:j],s[i:]...)"},
		{"changed endpoint", check + "i++;" + edit},
		{"captured", check + "f:=func(){j=8};f();" + edit},
		{"changed header", check + "if len(s)>0{s=s[1:]};" + edit},
		{"repeat", check + "for range 2{" + edit + "}"},
		{"wrong tail", check + "old:=len(s)+10;" + edit + ";clear(s[len(s):old])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func cut(s []byte,i,j int)[]byte{`+tc.body+`;return s}
func main(){s:=[]byte{1,2,3,4};v:=cut(s,1,3);println(len(v))}`)
			rejectProfiles(t, dir)
		})
	}
}

// A branch-local binding must not hide the header read after the join.
// In particular, the old length cannot justify an access to the new view.
func TestOrderedWindowJoinReject(t *testing.T) {
	for _, body := range []string{
		"if flag{s=edit.Cut(s,1,3)};println(s[3])",
		"if flag{if len(s)>0{s=edit.Cut(s,1,3)}};println(s[3])",
		"for range 2{s=edit.Cut(s,1,3)};println(len(s))",
		"s=edit.Cut(s,1,3);println(s[3])",
	} {
		t.Run(body, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "edit/edit.go", intervalLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/edit"
func use(flag bool){s:=[]byte{1,2,3,4};`+body+`}
func main(){use(true)}`)
			rejectProfiles(t, dir)
		})
	}
}
