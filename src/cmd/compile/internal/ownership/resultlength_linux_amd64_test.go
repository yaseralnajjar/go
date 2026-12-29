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

// The position carrying an explicit bound changes at both call boundaries.
// Reading the last element of the visible capacity also checks the runtime
// transfer of bytes beyond len, including through a shifted view.
func TestExplicitResultCapacity(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Pair(which int)([]byte,[]byte){
 a:=make([]byte,9000)
 b:=make([]byte,100)
 for i:=range a{a[i]=byte(i)}
 if which<0{return nil,b}
 if which==0{return a[:1:8193],b}
 h:=a[1:2:6]
 return h,b
}
func Prefix[T ~byte|~int](p []T) []T {
 a:=make([]T,len(p))
 copy(a,p)
 return a[:0:len(a)]
}`)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Swap(which int)([]byte,[]byte){
 a,b:=leaf.Pair(which)
 return b,a
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
import "example.org/check/mid"
func main(){
 for i:=-1;i<=1;i++{
  b,a:=mid.Swap(i)
  if len(b)!=100{return}
  if i<0{if a!=nil || cap(a)!=0{return};continue}
  if i==0&&cap(a)!=8193||i==1&&cap(a)!=5{return}
  v:=a[:cap(a)]
  for j,x:=range v{if x!=byte(i+j){return}}
 }
 p:=make([]int,3)
 p[2]=42
 s:=leaf.Prefix(p)
 if len(s)!=0 || cap(s)!=3{return}
 for i,n:=range s[:cap(s)]{if i==2 && n==42{println("ok")}}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestStaleResultCapacity(t *testing.T) {
	const start = "func Prefix()[]byte{a:=make([]byte,16);return a[:1"
	checkStaleEffect(t, start+":8]}", start+"]}", "p:=leaf.Prefix();if cap(p)==8", "cannot observe a capacity")
}

func TestRejectResultCapacity(t *testing.T) {
	for _, tc := range []struct{ name, ret, body string }{
		{"mixed", "if b{return a[:1:3]};return a[:1]", "println(cap(p))"},
		{"private bound", "return a[:1:cap(a)]", "println(cap(p))"},
		{"new growth", "return a[:1:1]", "p=append(p,1);println(cap(p))"},
		{"other slot", "return a[:1:3]", "x,y:=pair();println(len(p),len(x),cap(y))"},
		{"reassigned header", "v:=a[:1:3];v=a[:1];return v", "println(cap(p))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func prefix(b bool)[]byte{a:=make([]byte,16);`+tc.ret+`}
func pair()([]byte,[]byte){
 x:=prefix(true)
 y:=make([]byte,8)
 return x,y
}
func main(){p:=prefix(true);`+tc.body+`}`)
			rejectProfilesWith(t, dir, "cannot observe a capacity")
		})
	}
}
