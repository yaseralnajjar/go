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

func TestIndexedReceiveOperands(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func fill(i int)(r int){
 c:=make(chan int,3)
 c<-2;c<-1;c<-7
 defer func(){if recover()!=nil{r=9}}()
 var a [1]byte
 a[i]=byte(10*<-c+<-c)
 last:=<-c
 return int(a[0])+last
}
func produce(c chan int){for i:=range 4{c<-i+1}}
func main(){
 c:=make(chan int)
 go produce(c)
 b:=make([]byte,2)
 for i:=range b{b[i]=byte(<-c*10+<-c)}
 if b[0]==12&&b[1]==34&&fill(0)==28&&fill(1)==9{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestIndexedReceiveOperandReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"index call", "a[index()]=byte(<-c)"},
		{"unsafe index", "i:=len(a);a[i]=byte(<-c)"},
		{"operand effect", "a[0]=byte(index()+<-c)"},
		{"conditional", "var b [1]bool;b[0]=len(a)>0&&<-c==2;println(b[0])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func index()int{println("index");return 0}
func send(c chan int){c<-2}
func main(){
 c:=make(chan int)
 go send(c)
 a:=make([]byte,1)
 `+tc.body+`
 println(a[0])
}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestReceiveCallOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func note(i int) int { println(i); return i }
func join(a,b int) int { return 10*a+b }
func run(){
	c:=make(chan int,4)
	c<-1;c<-2;c<-3;c<-4
	println(join(note(<-c),<-c),note(7),<-c)
	i,j:=note(8),<-c
	println(i,j)
}
func main(){run()}`)
	checkProfiles(t, dir, "1\n7\n12 7 3\n8\n8 4\n")
}

// The unbuffered third receive cannot complete. It and the final call
// must stay behind the failing argument. The first call borrows a value
// and the deferred handler observes it during unwinding.
func TestReceiveCallUnwind(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func fail(n int) int { if n!=0 {panic(n)};return 0 }
func note(p *int) int { *p++;println(*p);return *p }
func main(){
	c:=make(chan int)
	go func(){c<-1;c<-2}()
	p:=new(int)
	defer func(){if recover()!=nil&&*p==1{println("pass")}}()
	println(note(p),<-c,fail(<-c),<-c,note(p))
}`)
	checkProfiles(t, dir, "1\npass\n")
}
