// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestWorkerParamOrder(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"evaluation", `
func next(x *int)int{*x++;return *x}
func w(a int,c chan<- int,b int,d chan<- int,z int){c<-a*100+b*10+z;d<-b}
func main(){
	x:=0
	c:=make(chan int)
	d:=make(chan int)
	go w(next(&x),c,next(&x),d,next(&x))
	a:=<-c
	b:=<-d
	if a==123 && b==2 && x==3{println("pass")}
}`},
		{"generic", `
func w[T ~int](a T,c chan<- T,b T){c<-a+b}
func main(){c:=make(chan int);go w(19,c,23);if <-c==42{println("pass")}}`},
		{"child", `
func leaf(i int,c chan<- int,j int){c<-i+j}
func w(i int,c chan<- int,j int){go leaf(i,c,j)}
func main(){c:=make(chan int);go w(19,c,23);if <-c==42{println("pass")}}`},
		{"loop", `
func w(a int,in <-chan int,b int,out chan<- int){x:=<-in;out<-x+a+b}
func main(){
	in:=make(chan int,65)
	out:=make(chan int,65)
	for i:=range 65{go w(i,in,2*i,out)}
	for range 65{in<-1}
	s:=0
	for range 65{s+=<-out}
	if s==65*97{println("pass")}
}`},
		{"trailing owner", `func w(i int,c chan int,p *int){c<-*p+i}
func main(){c:=make(chan int);p:=new(int);go w(1,c,p);if <-c==1{println("pass")}}`},
		{"owner", `
func w(a int,in <-chan *int,b int,out chan<- int){
 n:=a
 for p:=range in{n+=*p}
 out<-n+b
}
func main(){
 in:=make(chan *int)
 out:=make(chan int)
 go w(1,in,2,out)
 p:=new(39)
 in<-p
 close(in)
 if <-out==42{println("pass")}
}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.src)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestWorkerParamOrderReject(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"alias", `func w(i int,a chan int,b int,c chan int){a<-i;c<-b}
func main(){c:=make(chan int,2);go w(1,c,2,c);_=<-c}`},
		{"close sender", `func w(i int,c chan<- int){c<-i}
func main(){c:=make(chan int);go w(1,c);close(c)}`},
		{"close receiver", `func w(i int,c <-chan *int){p:=<-c;*p=i}
func main(){c:=make(chan *int);go w(1,c);close(c)}`},
		{"borrow", `func w(i int,c chan int,p *int){c<-*p+i}
func main(){c:=make(chan int);var n int;go w(1,c,&n);_=<-c}`},
		{"reuse after launch", `func w(i int,c chan int,p *int){c<-*p+i}
func main(){c:=make(chan int);p:=new(int);go w(1,c,p);*p++;_=<-c}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.src)
			rejectProfiles(t, dir)
		})
	}
}

func TestWorkerParamImported(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Send(left int,a chan<- int,right int,b chan<- int){
	a<-left
	b<-right
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	a:=make(chan int)
	b:=make(chan int)
	go leaf.Send(19,a,23,b)
	x:=<-a
	y:=<-b
	if x==19 && y==23{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}
