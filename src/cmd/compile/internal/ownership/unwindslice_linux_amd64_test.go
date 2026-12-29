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

// A normal error can carry two independent buffers of different types.
// A panic after either allocation must retire every acquired buffer and
// leave the caller's named result intact. Use a distinct concrete type
// for the first result to exercise the shape-to-caller conversion.
func TestGenericSliceErrorUnwind(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/l.go", `package leaf
import "errors"
//go:noinline
func Decode[T ~int](src []T,n int)([]T,int,[]byte,error){
 a:=make([]T,1,131073)
 if n==-1{panic(1)}
 b:=make([]byte,1,131074)
 if n==-2{panic(2)}
 if n==0{return nil,0,nil,errors.New("empty")}
 a[0]=src[n-1]
 b[0]=2
 if n==1{return a,1,b,errors.New("partial")}
 return a,2,b,nil
}
func Relay[T ~int](src []T,n int)([]T,int,[]byte,error){return Decode(src,n)}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type N int
func process(n int)(v int){
 v=99
 defer func(){if recover()!=nil{v++}}()
 src:=[]N{40,42}
 a,v,b,e:=leaf.Relay(src,n)
 src[0]=1
 if a==nil&&b==nil&&e!=nil&&e.Error()=="empty"{return 0}
 if len(a)==1&&len(b)==1{
  if e!=nil&&e.Error()=="partial"{return int(a[0])+int(b[0])+v}
  if e==nil{return int(a[0])+int(b[0])+v}
 }
 return -1
}
func discard(n int)(v int){
 defer func(){if recover()!=nil{v=7}}()
 src:=[]N{40,42}
 _,v,b,e:=leaf.Relay(src,n)
 if e!=nil&&len(b)>0{return v+int(b[0])}
 return -1
}
func main(){
 if process(-2)==100&&process(-1)==100&&process(0)==0&&process(1)==43&&process(2)==46&&process(3)==100&&discard(1)==3&&discard(-1)==7{println("ok")}
}`)
	compareOutputs(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(input io.Reader) error {
		counts := make(map[uint64]int)
		stats, err := readLedger(input, "ok\n", func(g generation, _ uint64) { counts[g.size]++ })
		if err != nil {
			return err
		}
		if counts[131073*8] != 8 || counts[131074] != 6 {
			return fmt.Errorf("retired allocations by size %v, stats %+v", counts, stats)
		}
		return nil
	})
}

func TestGenericSliceUnwind(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/l.go", `package leaf
func Pair[T ~int](x T)([]T,T,[]byte){
 p:=make([]T,1,131073)
 q:=make([]byte,1,131074)
 if x<0{panic(1)}
 p[0],q[0]=x,1
 return p,x,q
}
func New[T ~int](x T)[]T{a:=make([]T,1);if x<0{panic(1)};a[0]=x;return a}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type N int
func pair(x N)(r N){
 r=10
 defer func(){if recover()!=nil{r++}}()
 a,r,b:=leaf.Pair(x)
 if len(a)==1&&len(b)==1{return a[0]+r+N(b[0])}
 return -1
}
func one(x N)(r N){
 defer func(){if recover()!=nil{r=2}}()
 a:=leaf.New(x)
 if len(a)==1{return a[0]}
 return -1
}
func main(){println(pair(20),pair(-1),one(42),one(-1))}`)
	checkProfiles(t, dir, "41 11 42 2\n")
}

// A worker processes complete records, a partial result with an error
// and an odd final byte. The loop must terminate in all three cases,
// but the final read must still unwind on a truncated pair.
func TestWorkerDecode(t *testing.T) {
	dir := setup(t)
	write(t, dir, "codec/decode.go", `package codec

import "errors"

// Decode expands (count, value) pairs and returns the input offsets
// of the expanded bytes. A zero count terminates a partial record.
func Decode[T ~byte](src []T) ([]T, int, []int, error) {
	var decoded []T
	var offsets []int
	for i := 0; i < len(src); i += 2 {
		n := int(src[i])
		if n == 0 {
			return decoded, i, offsets, errors.New("zero count")
		}
		v := src[i+1]
		for range n {
			decoded = append(decoded, v)
			offsets = append(offsets, i)
		}
	}
	return decoded, len(src), offsets, nil
}`)
	write(t, dir, "main.go", `package main

import "example.org/check/codec"

type octet byte

func process(src []octet) (result int) {
	defer func() {
		if recover() != nil {
			result = -1
		}
	}()
	out, n, index, e := codec.Decode(src)
	if len(out) != len(index) {
		return -2
	}
	total := 0
	for i, v := range out {
		total += int(v) + index[i]
	}
	if e != nil {
		if e.Error() != "zero count" {
			return -3
		}
		return 1000 + total + n
	}
	return total + n
}

const count = 1 << 6

func work(k int, out chan<- int) {
	total := 0
	for i := range count {
		v := octet((i + k) & 31)
		src := []octet{3, v, 2, 7, 1, 6}
		n := 6
		want := 3*int(v) + 34
		if i%8 == 0 {
			n = 5
			want = -1
		} else if i%5 == 0 {
			src[2] = 0
			want = 1002 + 3*int(v)
		}
		x := process(src[:n])
		if x == want {
			total++
		}
	}
	out <- total
}
func main() {
	out := make(chan int, 4)
	for k := range 4 {
		go work(k, out)
	}
	n := 0
	for range 4 {
		n += <-out
	}
	println(n)
}`)
	checkProfiles(t, dir, "256\n")
}
