// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"testing"
)

// All three results commit together. A panic in either package must
// preserve the caller's old result and release both backing arrays.
func TestSliceCallUnwind(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Pair(n int)([]byte,int,[]int){
 a:=make([]byte,131073)
 b:=make([]int,131074)
 if n<0{panic(1)}
 if n==0{return nil,4,nil}
 a[5]=byte(n)
 return a,n,b
}`)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Forward(n int)([]byte,int,[]int){
 scratch:=make([]byte,190000)
 scratch[1]=42
 x,k,y:=leaf.Pair(n)
 if n==2{panic("middle")}
 return x,k+int(scratch[1]),y
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/mid"
func test(n int)(status int){
 status=17
 defer func(){if recover()!=nil{status+=100}}()
 x,status,y:=mid.Forward(n)
 if x==nil&&y==nil{return status}
 return int(x[5])+status+len(y)
}
func main(){
 if test(7)==131130&&test(0)==46&&test(-1)==117&&test(2)==117{println("ok")}
}`)
	compareOutputs(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		counts := make(map[uint64]int)
		stats, err := readLedger(r, "ok\n", func(g generation, _ uint64) { counts[g.size]++ })
		if err != nil {
			return err
		}
		if counts[131073] != 4 || counts[131074*8] != 4 || counts[190000] != 4 || stats.peakObjects != 3 {
			return fmt.Errorf("retired allocations by size %v, stats %+v", counts, stats)
		}
		return nil
	})
}

// Reuse the same call sites across successful nil results, discarded
// temporaries and failures after earlier iterations have committed.
func TestSliceCallUnwindLoop(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Make(n int)[]byte{
 a:=make([]byte,131073)
 if n<0{panic(1)}
 if n==0{return nil}
 a[5]=byte(n)
 return a
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func relay(n int)[]byte{return leaf.Make(n)}
func run(n int)(total int){
 defer func(){if recover()!=nil{total=-1}}()
 for i:=range 3{
  s:=relay(n-i)
  if s!=nil{total+=int(s[5])}
 }
 leaf.Make(n-3)
 return total
}
func main(){if run(4)==9&&run(3)==6&&run(2)==-1&&run(0)==-1{println("ok")}}`)
	checkProjection(t, dir, 131073, 14)
}

// A guard on a later result must still own the first result's array.
func TestSliceCallUnwindReturn(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func lookup(n int)([]byte,byte){
 b:=make([]byte,131073)
 b[1]=3
 return b,b[n]
}
func run(n int)(v int){
 defer func(){if recover()!=nil{v=-1}}()
 a,x:=lookup(n)
 return int(x)+len(a)
}
func main(){if run(1)==131076&&run(-1)==-1&&run(131073)==-1{println("ok")}}`)
	checkProjection(t, dir, 131073, 3)
}

// Empty allocations stay non-nil. An invalid size must reach the caller’s handler.
func TestSliceCallUnwindMake(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func allocate(n int)[]byte{
 a:=make([]byte,n)
 if n>0{a[n-1]=42}
 return a
}
func safe(n int)(r int){
 defer func(){if recover()!=nil{r=-1}}()
 a:=allocate(n)
 if a==nil{return -2}
 if n==0{return 0}
 return int(a[len(a)-1])
}
func main(){println(safe(-1),safe(0),safe(83),safe(1<<50))}`)
	checkProfiles(t, dir, "-1 0 42 -1\n")
}

func TestSliceCallUnwindReject(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Build(n int)[]byte{
 b:=make([]byte,131073)
 if n<0{panic(1)}
 return b
}`)
	for _, tc := range []struct{ name, body string }{
		{"uncaught", "b:=leaf.Build(-1);println(len(b))"},
		{"late recovery", "b:=leaf.Build(-1);defer func(){recover()}();println(len(b))"},
		{"different goroutine", "defer func(){recover()}();go leaf.Build(-1)"},
		{"indirect", "defer func(){recover()}();f:=leaf.Build;p:=&f;b:=(*p)(-1);println(len(b))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}

// A partial result accompanied by an error belongs to the caller.
// A bounds panic in the same function must leave no result to adopt.
func TestSliceErrorUnwind(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "io"
func Decode(src []byte,n int)([]byte,error){
 b:=make([]byte,131073)
 b[0]=src[n]
 if n==0{return nil,io.EOF}
 if n==1{return b,io.ErrShortBuffer}
 return b,nil
}`)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Forward(src []byte,n int)([]byte,error){
 return leaf.Decode(src,n)
}`)
	write(t, dir, "main.go", `package main
import ("example.org/check/mid";"io")
func test(n int)(v int){
 defer func(){if recover()!=nil{v=-1}}()
 src:=[]byte{1,2,3,4}
 b,e:=mid.Forward(src,n)
 if e==io.EOF&&b==nil{return 0}
 if e==io.ErrShortBuffer&&b[0]==2{return -len(b)}
 if e!=nil{return -2}
 return len(b)+int(b[0])
}
func main(){
 if test(-1)==-1&&test(0)==0&&test(1)==-131073&&test(3)==131077&&test(4)==-1{println("ok")}
}`)
	checkProjection(t, dir, 131073, 5)
}

func TestSliceImportSizeUnwind(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Make(n,k int)[]byte{b:=make([]byte,n,k);return b}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func test(n,k int)(v int){
 defer func(){if recover()!=nil{v=-1}}()
 b:=leaf.Make(n,k)
 if b==nil{return -2}
 return len(b)
}
func main(){println(test(-1,5),test(5,1),test(0,1<<50),test(3,3),test(0,0))}`)
	checkProfiles(t, dir, "-1 -1 -1 3 0\n")
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){b:=leaf.Make(2,-1);println(len(b))}`)
	rejectProfilesWith(t, dir, "call to panicking helper")
}
