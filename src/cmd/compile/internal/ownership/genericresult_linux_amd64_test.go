// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// The same integer shape is instantiated in both main and mid. Either
// producer can supply its body to the linker. The byte instantiation
// also exercises the same algorithm with a different allocation size.
func TestGenericSliceResults(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func New[T ~int|~byte](x T)[]T{
	a:=make([]T,1,4201)
	a[0]=x
	return a
}
func Both[T ~int|~byte](x T)([]T,[]T){return New(x),New(x+1)}
`)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Both(n int)([]int,[]int){return leaf.Both(n)}
`)
	write(t, dir, "main.go", `package main
import (
	"example.org/check/leaf"
	"example.org/check/mid"
)
type Byte byte
func F[T ~int]()[]T{return make([]T,2)}
func main(){
	s:=F[int]()
	a,b:=mid.Both(40)
	x,y:=leaf.Both(2)
	p,q:=leaf.Both(Byte(41))
	if len(s)!=2||len(a)!=1||len(b)!=1||len(x)!=1||len(y)!=1||len(p)!=1||len(q)!=1{return}
	if a[0]==40&&b[0]==41&&x[0]==2&&y[0]==3&&p[0]==41&&q[0]==42{println("ok")}
}`)
	checkProjection(t, dir, 4201*8, 4)
}

func TestGenericSlicePartition(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/partition.go", `package leaf
func Partition[T ~int|~uint8](p []T)([]T,[]T){
	var even,odd []T
	for _,v:=range p{
		if v&1==0{even=append(even,v)}else{odd=append(odd,v)}
	}
	return even,odd
}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type Number int
func main(){
	x:=[]Number{1,2,3,4}
	a,b:=leaf.Partition(x)
	clear(x)
	if len(a)!=2||len(b)!=2||a[0]!=2||a[1]!=4||b[0]!=1||b[1]!=3{return}
	var empty []byte
	c,d:=leaf.Partition(empty)
	if c==nil&&d==nil{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRejectGenericSliceResults(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"borrowed output", "func f[T ~int](x []T)([]T,[]T){a:=make([]T,1);return a,x}", "x:=[]int{1};f(x)"},
		{"one owner twice", "func f[T ~int]()([]T,[]T){a:=make([]T,1);return a,a}", "f[int]()"},
		{"pointer elements", "func f[T any]()[]T{return make([]T,1)}", "s:=f[*int]();println(len(s))"},
		{"observed capacity", "func f[T ~int]()([]T,[]T){a:=make([]T,1);b:=make([]T,2);return a,b}", "_,b:=f[int]();println(cap(b))"},
		{"indirect adapter", "func f[T ~int]()[]T{return make([]T,1)}", "g:=f[int];p:=&g;s:=(*p)();println(len(s))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.decl+"\nfunc main(){"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}
