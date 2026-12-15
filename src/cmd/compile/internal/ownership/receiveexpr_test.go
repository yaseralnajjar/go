// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestReceiveOperands(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func produce(c chan<- int){
 for i:=range 10{c<-i+1}
}
func relay(in <-chan int,out chan<- int){
 out<- <-in+10*<-in
 out<- <-in
}
func combine(a,b int)int{return a*100+b}
func private()int{
 c:=make(chan int,3)
 c<-1
 c<-2
 c<-3
 return <-c*100 + <-c*10 + <-c
}
func main(){
 a:=make(chan int)
 b:=make(chan int)
 go produce(a)
 go relay(a,b)
 x:=1 + <-b
 y:=combine(<-b,<-a)
 z:=0
 z+=1 + <-a
 j,k:= <-a,<-a
 println(x,y,z,j,k,<-a,<-a,<-a)
 println(private())
}`)
	checkProfiles(t, dir, "22 304 6 6 7 8 9 10\n123\n")
}
