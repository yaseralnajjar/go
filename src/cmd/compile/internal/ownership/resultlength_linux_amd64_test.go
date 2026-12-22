// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// Each parameter can supply a different extent. The two forwarding
// boundaries reverse the tuple twice, without copying the backing arrays.
func TestFreshResultLengths(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Transform[T ~byte|~int](src []T) []T {
	dst:=make([]T,len(src))
	for i,x:=range src {dst[i]=x+1}
	return dst
}
func Pair(a,b []byte)([]byte,[]byte) {
	x:=Transform(b)
	y:=Transform(a)
	return x,y
}
func Replace(src,other []byte) []byte {
	x:=make([]byte,len(other))
	y:=Transform(src)
	x=y
	return x
}
func Rotate(src []byte) []byte {
	a:=make([]byte,len(src))
	b:=Transform(src)
	for i,x:=range src {
		a[i]=x+1
		a,b=b,a
	}
	return a
}`)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Swap(a,b []byte)([]byte,[]byte) {
	x,y:=leaf.Pair(a,b)
	return y,x
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/mid"
import "example.org/check/leaf"
func dot(a,b []byte) int {
	x,y:=mid.Swap(a,b)
	n:=0
	for i,v:=range a {n+=int(v)*int(x[i])}
	for i,v:=range b {n+=int(v)*int(y[i])}
	return n
}
func total(a []int) int {
	x:=leaf.Transform(a)
	n:=0
	for i,v:=range a{n+=x[i]*v}
	return n
}
func replaced(a,b []byte) int {
	x:=leaf.Replace(a,b)
	n:=0
	for i,v:=range a {n+=int(v)*int(x[i])}
	return n
}
func rotate(src []byte) int {
	a:=leaf.Rotate(src)
	b:=leaf.Transform(src)
	n:=0
	for i,v:=range src{
		a,b=b,a
		n+=int(a[i])*int(v)
	}
	return n
}
func main(){
	src:=make([]byte,4201)
	src[0]=3
	src[4200]=7
	if rotate(src)!=68||rotate(nil)!=0{return}
	if dot([]byte{1,2},[]byte{3,4,5})!=70||dot(nil,nil)!=0{return}
	if total([]int{6,7})!=98||replaced([]byte{1,2,3},nil)!=20{return}
	println("ok")
}`)
	checkProjection(t, dir, 4201, 3)
}

func TestFreshResultLengthsReject(t *testing.T) {
	for _, tc := range []struct{ name, body, use string }{
		{"nil branch", "if flag{return nil};return dst", ""},
		{"different source", "if flag{return make([]byte,len(b))};return dst", ""},
		{"mutated parameter", "a=b;return make([]byte,len(a))", ""},
		{"move", "q:=make([]byte,len(b));if flag{dst,q=q,dst};return dst", ""},
		{"view", "if len(dst)==0{return dst};return dst[1:]", ""},
		{"capacity", "return make([]byte,0,len(a))", ""},
		{"wrong argument", "return make([]byte,len(b))", ""},
		{"new input", "return dst", "a=append(a,1)"},
		{"new result", "return dst", "out=out[:0]"},
		{"growth", "return append(dst,1)", "for i:=range out{a[i]++}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
func Build(a,b []byte,flag bool) []byte {
	dst:=make([]byte,len(a))
	clear(dst)
	`+tc.body+`
}`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(a,b []byte){
	out:=leaf.Build(a,b,true)
	`+tc.use+`
	for i:=range a{out[i]++}
}
func main(){run([]byte{1,2},[]byte{3})}`)
			rejectProfiles(t, dir)
		})
	}
}
