// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestNamedBranch(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"closure continue", `f:=func()int{return *p};L:for range 2{n+=f();continue L}`},
		{"closure break", `f:=func()int{return *p};L:for range 2{n+=2*f();break L}`},
		{"continue", `L:for i:=0;i<2;i++{for range 3{switch i{case 0:n+=*p;continue L;case 1:n+=21;continue L};n++}}`},
		{"break", `L:for range 2{for range 3{switch n{case 0:n+=2*(*p);break L};n++}}`},
		{"break switch", `L:switch *p{case 21:for range 3{n+=42;break L};n++;default:n++}`},
		{"continue switch", `L:for range 2{switch *p{case 21:n+=*p;continue L};n++}`},
		{"break and fallthrough", `L:switch *p{case 21:n+=21;fallthrough;default:for range 2{n+=21;break L};n++}`},
		{"continue through shadow", `L:for range 2{switch *p{case 21:for range 2{n+=*p;continue L}};n++}`},
		{"selected send", `c:=make(chan *int);d:=make(chan int);go consume(c,d)
		L:select{case c<-new(42):for range 2{n=<-d;break L};n++}`},
		{"inner break", `L:for range 2{switch n{case 0:n+=21;break;default:n+=21;break L};if n==42{n++}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func consume(c chan *int,d chan int){q:=<-c;d<-*q}
func cell()*int{return new(21)}
func main(){p:=cell();n:=0;`+tc.body+`;if n==42&&*p==21{println("ok")}}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRejectNamedBranch(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"continued move", `L:for range 2{for range 1{q:=p;c:=make(chan *int,1);c<-q;continue L}}`},
		{"lost at break", `L:for range 2{switch n{case 1:q:=p;c:=make(chan *int,1);c<-q;break L}};_=*p`},
		{"lost at switch", `L:switch n{case 1:for range 2{q:=p;c:=make(chan *int,1);c<-q;break L}};_=*p`},
		{"pin on break", `L:switch n{case 1:switch n{case 1:defer inc(p);break L}};q:=p;_=*q`},
		{"closure across turn", `f:=func()int{return *p};L:for range 2{_=f();for range 1{q:=p;c:=make(chan *int,1);c<-q;continue L}}`},
		{"backward goto", `L:for range 2{q:=p;_=*q;goto L}`},
		{"forward move", `if n==1{q:=p;c:=make(chan *int,1);c<-q;goto L};L:_=*p`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func inc(p *int){*p++}
func test(n int){p:=new(int);`+tc.body+`}
func main(){test(1)}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestForwardExits(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func cell(v int)*int{return new(v)}
func classify(n int)int{
 p:=cell(10)
 sum:=0
 if n==0 {goto finish}
 for range 3{
  q:=cell(n)
  if *q==1{goto middle}
  if *q==2{goto finish}
  sum+=*q
 }
 if n==4{goto last}
middle:
 sum+=*p
finish:
 sum++
last:
 return sum
}
func main(){
 for i:=range 5 {println(classify(i))}
 p:=cell(42)
 goto end
end:
 println(*p)
}`)
	checkProfiles(t, dir, "1\n11\n1\n20\n12\n42\n")
}
