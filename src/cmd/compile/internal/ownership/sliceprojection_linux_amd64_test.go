// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"testing"
)

// A result carries only a Go slice header. The caller must be able to
// grow or release it without knowing about the original allocation.
func TestProjectedSliceResult(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Data(which int) []byte {
 b:=make([]byte,9000)
 for i:=range b{b[i]=byte(i)}
 switch which{
 case 0:
  v:=b[1:]
  return v
 case 1:
  return b[2:5:5]
 case 2:
  return b[9000:]
 case 3:
  return b[:0:0]
 }
 return b[:1]
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 for i:=range 5{
  b:=leaf.Data(i)
  if b==nil{return}
  length,offset:=0,0
  switch i{
  case 0:length,offset=8999,1
  case 1:length,offset=3,2
  case 4:length=1
  }
  b=append(b,99)
  if len(b)!=length+1{return}
  for j,v:=range b {
   if j==length{if v!=99{return}}else if v!=byte(j+offset){return}
  }
 }
 println("ok")
}`)
	checkProjection(t, dir, 9000, 5)
}

// A channel carries the private storage record. A transfer need not
// repack the array, even when the first element is at an odd offset.
// Growing from a clipped window must retire the original allocation
// only after copying both the destination and its overlapping source.
func TestProjectedSliceChannel(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func send(c chan<- [][3]byte){
 defer close(c)
 for i:=range 4 {
  b:=make([][3]byte,3001)
  for j:=range b{b[j]=[3]byte{byte(j),2,3}}
  switch i {
  case 0: c<-b[1:4:4]
  case 1: c<-b[3001:]
  case 2: c<-b[2:3]
  default: v:=b[:];c<-v
  }
 }
}
func main(){
 c:=make(chan [][3]byte,2)
 go send(c)
 i:=0
 for b:=range c{
  length,offset:=0,0
  switch i{
  case 0:length,offset=3,1
  case 2:length,offset=1,2
  case 3:length=3001
  }
  if b==nil||len(b)!=length{return}
  b=append(b,b...)
  b=append(b,[3]byte{42,2,3})
  for j,v:=range b {
   if v[1]!=2||v[2]!=3{return}
   k:=j
   if k>=length{k-=length}
   if k==length{if v[0]!=42{return}}else if v[0]!=byte(k+offset){return}
  }
  i++
 }
 if i==4{println("ok")}
}`)
	checkProjection(t, dir, 9003, 4)
}

func checkProjection(t *testing.T, dir string, size uint64, want int) {
	t.Helper()
	compareOutputs(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		n := 0
		stats, err := readLedger(r, "ok\n", func(g generation, _ uint64) {
			if g.size == size {
				n++
			}
		})
		if err != nil {
			return err
		}
		if n != want || stats.acquired != stats.released {
			return fmt.Errorf("released %d original arrays, want %d, allocations %+v", n, want, stats)
		}
		return nil
	})
}

// Two unread messages and an unmatched third send take separate cleanup
// paths. In all three cases the release must use the original base.
func TestProjectedSliceShutdown(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
func send(c chan<- []byte, ready chan<- int){
 for i:=range 3{
  b:=make([]byte,8193)
  if i==2{ready<-len(c)}
  c<-b[5:7:8]
 }
 println("unexpected")
}
func main(){
 c:=make(chan []byte,2)
 ready:=make(chan int)
 go send(c,ready)
 n:=<-ready
 time.Sleep(time.Millisecond)
 if n==2{println("ok")}
}`)
	// Ordinary Go may terminate a blocked worker at process exit.
	// Checked execution must also account for all of its storage.
	checkProjection(t, dir, 8193, 3)
}

// Each handoff changes the header, but the last one still has to free
// the complete allocation received from the sender.
func TestProjectedSliceChain(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func part() []byte {
 b:=make([]byte,9000)
 for i:=range b{b[i]=byte(i)}
 v:=b[2:]
 w:=v
 return w[3:100:100]
}
func send(c chan<- []byte){
 b:=part()
 if len(b)<3{return}
 v:=b[1:]
 w:=v
 c<-w[1:]
}
func main(){
 var out []byte
 c:=make(chan []byte,1)
 go send(c)
 {
  b:=<-c
  if len(b)<5{return}
  v:=b[2:]
  w:=v
  out=w[2:]
 }
 if len(out)!=91{return}
 for i,v:=range out{if v!=byte(i+11){return}}
 println("ok")
}`)
	checkProjection(t, dir, 9000, 1)
}

// A call through a reader may borrow its input and return a separate
// allocation. The result must survive replacement of the input.
func TestInterfaceFreshResult(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "io"
func F(r io.Reader,p []byte)([]byte,error){
 _,e:=r.Read(p)
 return make([]byte,9000),e
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
`+readerMethods+`
func main(){
 p:=make([]byte,131073)
 v,e:=leaf.F(Source(7),p)
 if e!=nil||len(v)!=9000||p[0]!=7{return}
 v[0]=42
 w,err:=leaf.F(Source(0),p)
 p=nil
 if err==io.EOF&&len(w)==9000&&w[0]==0&&v[0]==42{println("ok")}
}`)
	checkProjection(t, dir, 9000, 2)
}

// The release size of a three-byte element slice follows the capacity,
// even when the sender publishes only one element. A shifted base must
// still be repacked. Exercise the result ABI before a channel handoff.
func TestProjectedSliceTrim(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Frame(shift bool)[][3]byte{
 a:=make([][3]byte,65537)
 for i:=range a{a[i]=[3]byte{byte(i),2,3}}
 if shift{return a[1:2:32770]}
 return a[:1:32769]
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func send(ch chan<- [][3]byte){
 for i:=range 2{a:=leaf.Frame(i==1);ch<-a}
}
func main(){
 ch:=make(chan [][3]byte,2)
 go send(ch)
 for i:=range 2{
  a:=<-ch
  if len(a)!=1{return}
  for _,v:=range a{if v[0]!=byte(i)||v[1]!=2||v[2]!=3{return}}
 }
 println("ok")
}`)
	compareOutputs(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		var small, large int
		stats, err := readLedger(r, "ok\n", func(g generation, _ uint64) {
			switch g.size {
			case 3 * 32769:
				small++
			case 3 * 65537:
				large++
			}
		})
		if err != nil {
			return err
		}
		if stats.trims != 1 || small != 2 || large != 1 {
			return fmt.Errorf("unexpected transfer sizes %d/%d, %+v", small, large, stats)
		}
		return nil
	})
}
