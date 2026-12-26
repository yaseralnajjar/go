// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestRuneSnapshots(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Text(a []rune)string{return string(a)}
`)
	write(t, dir, "main.go", `package main
import ("example.org/check/leaf";"unicode/utf16")
func main(){
 var empty []rune
 if string(empty)!=""{return}
 a:=[]rune{0,0x7f,0x80,0x7ff,0x800,0xd7ff,0xd800,0xdfff,0xe000,0xffff,0x10000,0x10ffff,0x110000,-1}
 b:=string(a)
 c:=leaf.Text(a)
 a[0]=65
 if b!=c||b!="\x00\x7f\u0080\u07ff\u0800\ud7ff��\ue000\uffff\U00010000\U0010ffff��"{return}
 d:=string(a[0:3])
 if d!="A\x7f\u0080"{return}
 bad:=utf16.Decode([]uint16{0xdc00,0xd800,65,0xd800,0xd800,0xdc00,0xdbff})
 if string(bad)!="��A�\U00010000�"{return}
 println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

// Each scalar contributes four UTF-8 bytes. A copy must survive
// mutation and the transferred input must remain a separate owner.
func TestRuneSnapshotTransfer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func read(c <-chan []rune, done chan<- int){
 n:=0
 for a:=range c{
  b:=string(a)
  for i:=range a{a[i]=65}
  for _,r:=range b{if r!=0x10ffff{n=-1000000};n++}
 }
 done<-n
}
func main(){
 c:=make(chan []rune,2)
 done:=make(chan int)
 go read(c,done)
 for range 17{
  a:=make([]rune,1025,1031)
  for i:=range a{a[i]=0x10ffff}
  c<-a
 }
 close(c)
 if <-done==17*1025{println("ok")}
}`)
	checkProjection(t, dir, 4100, 17)
}

func TestRuneSnapshotExit(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func text(a []rune,fail bool)(n int){
 defer func(){if recover()!=nil{n=-1}}()
 s:=string(a)
 a[0]=0x7f
 if fail{panic(1)}
 return len(s)
}
func main(){
 a:=make([]rune,1367)
 for i:=range a{a[i]=0xd800}
 first:=text(a,true)
 a[0]=0xdfff
 second:=text(a,false)
 if first==-1&&second==4101{println("ok")}
}`)
	checkProjection(t, dir, 4101, 2)
}

func TestRuneSnapshotAfterSend(t *testing.T) {
	dir := setup(t)
	for _, src := range []string{"a", "a[:1]"} {
		write(t, dir, "main.go", `package main
func read(c <-chan []rune,done chan<- int){a:=<-c;done<-len(a)}
func main(){
 a:=make([]rune,1200)
 c:=make(chan []rune,1)
 done:=make(chan int)
 go read(c,done)
 c<-a
 println(string(`+src+`))
 println(<-done)
}`)
		rejectProfilesWith(t, dir, "slice sender must preserve the original header")
	}
}
