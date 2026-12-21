// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestGenericCallback(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"direct", `
 a:=[]int{1,3,5,8}
 n:=5
 i:=slices.IndexFunc(a,func(v int)bool{return v>=n})
 j,ok:=slices.BinarySearchFunc(a,n,cmp)
 found:=slices.ContainsFunc(a,func(v int)bool{return v==n})
 same:=slices.EqualFunc(a,a,func(x,y int)bool{return x==y})
 ordered:=slices.IsSortedFunc(a,cmp)
 println(i,j,ok,found,same,ordered,slices.CompareFunc(a,a,cmp))`, "2 2 true true true true 0\n"},
		{"named", `
 a:=[]left{11,4,7}
 b:=[]right{11,4,7}
 x:=slices.ContainsFunc(a,func(v left)bool{return v==7})
 y:=slices.ContainsFunc(b,func(v right)bool{return v==8})
 same:=slices.EqualFunc(a,b,func(x left,y right)bool{return right(x)==y})
 println(x,y,same)`, "true false true\n"},
		{"aggregate", `
 a:=make([]entry,3)
 a[0].value=9
 a[2].value=8
 i:=slices.IndexFunc(a,func(e entry)bool{return e.value==8})
 println(i)`, "2\n"},
		{"mutation", `
 a:=[]int{2,4,7,8}
 count:=0
 n:=slices.IndexFunc(a,func(x int)bool{count++;return x%2!=0})
 m:=slices.IndexFunc(a,func(x int)bool{count++;return x<0})
 println(n,m,count)`, "2 -1 7\n"},
		{"local", `
 a:=[]int{9,2,7,6}
 f:=cmp
 println(slices.MinFunc(a,f),slices.MaxFunc(a,f),f(7,2))`, "2 9 5\n"},
		{"extrema", `
 a:=[]int{9,2,7,6}
 b:=[]int{3}
 println(slices.MinFunc(a,cmp),slices.MaxFunc(a,cmp),slices.MinFunc(b,cmp))`, "2 9 3\n"},
		{"empty", `
 var a []int
 i:=slices.IndexFunc(a,func(x int)bool{return x==1})
 j,ok:=slices.BinarySearchFunc(a,3,cmp)
 println(i,j,ok,slices.ContainsFunc(a,positive))`, "-1 0 false false\n"},
		{"multiple", `
 a:=[]int{0,2,3}
 b:=[]int{0,0,-2}
 println(slices.ContainsFunc(a,positive),slices.ContainsFunc(b,positive),slices.IndexFunc(b,positive))`, "true false -1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "slices"
type left int
type right int
type entry struct{value int; tag byte}
func cmp(a,b int)int{return a-b}
func positive(x int)bool{return x>0}
func main(){`+tc.body+`}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestGenericCallbackForward(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "slices"
func Any[T ~int](a []T,test func(T)bool)bool{return slices.ContainsFunc(a,test)}`)
	write(t, dir, "relay/relay.go", `package relay
import "example.org/check/leaf"
func Test[T ~int](a []T,f func(T)bool)bool{return leaf.Any(a,f)}
func Above(a []int,x int)bool{return Test(a,func(v int)bool{return v>x})}`)
	write(t, dir, "main.go", `package main
import "example.org/check/relay"
type number int
func main(){
 a:=[]int{0,1,4,9}
 b:=[]number{0,1,4,9}
 x:=relay.Above(a,4)
 count:=0
 y:=relay.Test(b,func(v number)bool{count++;return v>5})
 println(x,y,count)
}`)
	checkProfiles(t, dir, "true true 4\n")
}

func TestGenericCallbackReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"zero", `a:=make([]int,0,8);println(slices.MinFunc(a,cmp))`},
		{"nil", `println(slices.MaxFunc([]int(nil),cmp))`},
		{"shared", `a:=[]int{1};b:=make([]int,0);println(slices.MinFunc(a,cmp),slices.MinFunc(b,cmp))`},
		{"nilCallback", `a:=[]int{1};println(slices.IndexFunc(a,nil))`},
		{"alias", `a:=[]int{1};println(slices.IndexFunc(a,func(v int)bool{if len(a)>0{a[0]++};return v==0}))`},
		{"variable", `a:=[]int{1};f:=cmp;f=nil;println(slices.MaxFunc(a,f))`},
		{"wrapper", `a:=[]int{1};f:=slices.IndexFunc[[]int,int];println(f(a,func(v int)bool{return v==1}))`},
		{"reassign", `a:=[]int{1};_=slices.ContainsFunc(a,func(v int)bool{a=a[:0];return v==1})`},
		{"defer", `a:=[]int{1};defer slices.MinFunc(a,cmp)`},
		{"go", `a:=[]int{1};go slices.MaxFunc(a,cmp)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "slices"
func cmp(a,b int)int{return a-b}
func main(){`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestGenericCallbackWorker(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "slices"
func cmp(a,b int)int{return a-b}
func valid(b []int)bool{
 for i:=len(b)-1;i>=1;i--{
  if b[i-1]>=b[i]{return false}
 }
 return true
}
func run(c chan int,n int){
 b:=make([]int,32)
 for i:=range b{b[i]=2*i}
 i,ok:=slices.BinarySearchFunc(b,n,cmp)
 if ok&&slices.IsSortedFunc(b,cmp)&&valid(b){c<-i}else{c<- -1}
}
func main(){
 c:=make(chan int,2)
 go run(c,2)
 go run(c,62)
 a:=<-c
 b:=<-c
 if valid(nil)&&valid([]int{1}){println(a+b)}
}`)
	checkProfiles(t, dir, "32\n")
}

func TestGenericCallbackPrivateCopy(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func First[T ~int](a []T,f func(T)bool)int{
 for i:=range a{if f(a[i]){return i}}
 return -1
}`)
	write(t, dir, "relay/relay.go", `package relay
import "example.org/check/leaf"
func Find(a []int)int{return leaf.First(a,func(v int)bool{return v==3})}`)
	write(t, dir, "main.go", `package main
import("example.org/check/relay";"example.org/check/leaf")
func main(){
 a:=[]int{1,2,3,4}
 x:=2
 i:=leaf.First(a,func(v int)bool{return v==x})
 j:=relay.Find(a)
 println(i,j)
}`)
	checkProfiles(t, dir, "1 2\n")
}
