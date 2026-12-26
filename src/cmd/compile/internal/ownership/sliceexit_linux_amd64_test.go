// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"io"
	"testing"
)

// Before return, successful recovery must release the candidate and
// return zero values. A panic raised by a defer during return already
// has committed results. Recovery preserves that selected array.
func TestOwnedSliceRecovery(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/produce.go", `package leaf
import "io"
func fail(){panic("second")}
func put(b []byte,v byte){if len(b)>0{b[0]=v}}
func Produce(n,mode int)([]byte,int,error){
 defer func(){if recover()!=nil{}}()
 tmp:=make([]byte,131073)
 defer put(tmp,9)
 b:=make([]byte,n)
 defer put(b,5)
 defer put(b,7)
 if mode==1{panic("before return")}
 if mode==2{b[n]=1}
 if mode==3{defer fail()}
 if mode==4{defer fail();panic("first")}
 if mode==5{return nil,n,io.ErrShortBuffer}
 if mode==6{return tmp,n,io.EOF}
 return b,n,io.EOF
}
func Grow(n int)[]byte{
 defer func(){if recover()!=nil{}}()
 var b []byte
 for i:=range 131073{
  b=append(b,byte(i))
  if i==n{panic("stop")}
 }
 return b
}
`)
	write(t, dir, "main.go", `package main
import ("example.org/check/leaf";"io")
func check(n,mode int)bool{
 b,k,e:=leaf.Produce(n,mode)
 if n<0||mode==1||mode==2||mode==4{return b==nil&&k==0&&e==nil}
 if k!=n{return false}
 if mode==5{return b==nil&&e==io.ErrShortBuffer}
 if e!=io.EOF||b==nil{return false}
 if mode==6{return len(b)==131073&&b[0]==9}
 return len(b)==n&&(len(b)==0||b[0]==5)
}
func main(){
 for mode:=range 7{
  if !check(-1,mode)||!check(0,mode)||!check(1,mode)||!check(131075,mode){return}
 }
 a:=leaf.Grow(131072)
 b:=leaf.Grow(-1)
 if a==nil&&len(b)==131073{println("pass")}
}`)
	compareOutputs(t, dir, "pass\n")
	checkLedgerProfiles(t, dir, func(input io.Reader) error {
		stats, err := readLedger(input, "pass\n", func(generation, uint64) {})
		if err == nil && (stats.acquired == 0 || stats.acquired != stats.released || stats.peakObjects > 5) {
			t.Errorf("recovery lifetimes: %+v", stats)
		}
		return err
	})
}

func TestOwnedSliceDeferOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func count(n int)int{println("result",n);return n}
func produce(n int)([]byte,int){
 defer println("last",n)
 b:=make([]byte,0)
 for i:=range n{b=append(b,byte(i))}
 if n==0{defer println("empty");return nil,count(0)}
 defer println("first",n)
 return b,count(len(b))
}
func main(){
 for n:=range 2{b,k:=produce(n);println(b==nil,k)}
}`)
	checkProfiles(t, dir, "result 0\nempty\nlast 0\ntrue 0\nresult 1\nfirst 1\nlast 1\nfalse 1\n")
}

func TestRejectOwnedSliceExit(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"uncaught", "if n<0{panic(1)};return b"},
		{"conditional recovery", "if n==0{defer func(){if recover()!=nil{}}()};if n<0{panic(1)};return b"},
		{"detached record", "defer save(b);b=append(b,7);return b"},
		{"captured result", "defer func(){b=nil}();return b"},
		{"borrow on return", "defer save(b);if n==0{return src};return b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func save(b []byte){if len(b)>0{b[0]=1}}
func build(src []byte,n int)[]byte{
 b:=make([]byte,131072)
 `+tc.body+`
}
func main(){src:=make([]byte,5);got:=build(src,1);println(len(got))}`)
			rejectProfiles(t, dir)
		})
	}
}
