// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"testing"
)

func TestSharedDrain(t *testing.T) {
	for _, capacity := range []int{0, 1, 3, 256, 257, 1025} {
		t.Run(fmt.Sprint(capacity), func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(`package main
type Number int16
type OK bool
func produce(c chan<- Number){
	for i:=range 700{c<- Number(i-350)}
	close(c)
}
func main(){
	c:=make(chan Number,%d)
	go produce(c)
	var ok OK
	var value Number
	value,ok=<-c
	if !ok||value!=-350{return}
	sum:=0
	for v:=range c{
		if v==0 {continue}
		sum+=int(v)
		if v==10{break}
	}
	for value=range c{sum+=int(value)}
	if value!=349||sum!=0||len(c)!=0||cap(c)!=%d{return}
	value,ok=<-c
	if ok||value!=0{return}
	x:=<-c
	if x!=0{return}
	select{case x=<-c:if x!=0{return};default:return}
	select{case x,ok:=<-c:if x!=0||ok{return};default:return}
	for range c{return}
	println("pass")
}`, capacity, capacity))
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestClosedBool(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func finish(c chan bool){c<-false;c<-true;close(c)}
func main(){
	c:=make(chan bool,1)
	go finish(c)
	x,ok:=<-c
	if x||!ok{return}
	x,x=<-c
	if !x{return}
	x,x=<-c
	if x{return}
	println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestCloseQueuedReceivers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func listen(c <-chan int){for range c{println("unexpected")}}
func finish(c chan<- int){close(c)}
func main(){
	c:=make(chan int)
	for range 63{go listen(c)}
	go finish(c)
	v,ok:=<-c
	if !ok&&v==0{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestReceiveReady(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func idle(c <-chan int){}
func main(){
	c:=make(chan int,1)
	go idle(c)
	x,ok:=7,true
	select{case x,ok=<-c:return;default:}
	if x!=7||!ok{return}
	c<-0
	select{case x,ok=<-c:if x==0&&ok{println("pass")};default:return}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestSelectIndexedStatus(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func idle(c <-chan int){}
func main(){
	c:=make(chan int,1)
	go idle(c)
	var a [1]bool
	select{case _,a[0]=<-c:return;default:}
	if a[0]{return}
	c<-7
	select{case _,a[0]=<-c:default:return}
	if !a[0]{return}
	close(c)
	select{case _,a[0]=<-c:default:return}
	if !a[0]{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestMainCloses(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func read(c <-chan int){for v:=range c{if v!=9{println("bad")}}}
func main(){
	c:=make(chan int)
	go read(c)
	c<-9
	close(c)
	if v,ok:=<-c;ok||v!=0{return}
	for range c{return}
	println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}
