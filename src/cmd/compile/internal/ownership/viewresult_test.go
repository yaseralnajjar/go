// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const viewLibrary = `package leaf
func Buffer()[]int{return make([]int,2,4096)}
func Short()[]int{return make([]int,0,4096)}
func All(s []int)[]int{return s}
func Left(s []int)[]int{return s[:1:1]}
func Right(s []int)[]int{return s[1:2:2]}
func Tail(s []int)[]int{return s[1:]}
func Head(s []int)[]int{return s[:1]}
func Empty(s []int)[]int{return s[:0:0]}
func Set(a,b []int){if len(a)>0{a[0]=2};if len(b)>0{b[0]=4}}
`

func TestViewResult(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", viewLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func head(s []int)[]int{return s[:1]}
func main(){
	s:=make([]int,1,2)
	a:=leaf.Left(s)
	b:=leaf.Right(s)
	leaf.Set(a,b)
	v:=head(s)
	if v[0]!=2 || b[0]!=4 || cap(v)!=2 || cap(a)!=1{return}
	s=append(s,3)
	if b[0]!=3{return}
	arr:=make([]int,2)
	arr[1]=s[1]
	t:=leaf.Tail(arr)
	arr=append(arr,8)
	arr[1]=9
	if t[0]!=3 || len(t)!=1{return}
	u:=leaf.All(arr)
	if u[1]!=9{return}
	var z []int
	zero:=leaf.Empty(z)
	if zero!=nil{return}
	println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestViewResultReject(t *testing.T) {
	for _, tc := range []struct{ name, code, want string }{
		{"capacity", "s:=make([]int,1);b:=leaf.Right(s);read(b)", "cannot prove bounds"},
		{"length", "s:=make([]int,0,2);b:=leaf.Tail(s);read(b)", "cannot prove bounds"},
		{"overlap", "s:=make([]int,2);a:=leaf.Head(s);b:=leaf.Right(s);leaf.Set(a,b)", "overlapping exclusive"},
		{"returned overlap", "s:=leaf.Buffer();a:=leaf.Head(s);b:=leaf.Right(s);leaf.Set(a,b)", "overlapping exclusive"},
		{"returned growth", "s:=leaf.Buffer();for range 2{v:=leaf.Left(s);s=append(s,1);read(v)}", "ownership:"},
		{"returned backedge", "s:=leaf.Buffer();for range 2{v:=leaf.Left(s);for range 2 {read(v);s=append(s,1)}}", "ownership:"},
		{"short returned length", "s:=leaf.Short();v:=leaf.Tail(s);read(v)", "cannot prove bounds"},
		{"growth", "var s []int;s=append(s,1);a:=leaf.All(s);s=append(s,2);read(a)", "ownership:"},
		{"defer", "s:=make([]int,1);defer leaf.Head(s)", "defining local"},
		{"lost owner", "s:=make([]int,1);a:=leaf.Head(s);a=append(a,1);read(a)", "ownership:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", viewLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func read([]int){}
func main(){`+tc.code+`}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected %q: %v %s", tc.want, err, out)
			}
		})
	}
}

func TestFactoryViewResult(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", viewLibrary)
	write(t, dir, "main.go", `package main
import (
	"example.org/check/leaf"
	"slices"
)
func main(){
	a:=leaf.Buffer()
	left:=leaf.Left(a)
	right:=leaf.Right(a)
	leaf.Set(left,right)
	tail:=leaf.Tail(a)
	if len(a)!=2||len(tail)!=1||cap(tail)!=4095||left[0]!=2||tail[0]!=4{return}
	b:=slices.Clone(a)
	v:=leaf.Right(b)
	clear(a)
	if v[0]!=4{return}
	b=append(b,v...)
	if len(b)==3&&b[2]==4{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}
