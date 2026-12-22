// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestRecursiveUnwind(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"void", `func walk(n int){if n<=0{panic(1)};walk(n-1);println("bad")}
func main(){defer func(){if recover()!=nil{println("ok")}}();walk(2000)}`},
		{"positive relay", `func f(i int){g(i)}
func g(i int){if i==0{panic(1)};f(i-1)}
func main(){defer func(){if recover()!=nil{println("ok")}}();f(1)}`},
		{"forwarding cycle", `func first(n int){if n<=0{panic(1)};second(n)}
func second(n int){if n<=0{return};first(n-1)}
func main(){defer func(){if recover()!=nil{println("ok")}}();first(501)}`},
		{"borrow", `func walk(p []byte){if len(p)==0{panic(1)};walk(p[1:])}
func run(p []byte)(caught bool){
	defer func(){if recover()!=nil{caught=true}}()
	walk(p)
	return false
}
func main(){
	p:=make([]byte,4096)
	p[0]=42
	if run(p)&&p[0]==42{println("ok")}
}`},
		{"mutual", `func first(n int){if n<=0{return};second(n-1)}
func second(n int){if n<=0{panic(1)};first(n-1)}
func main(){defer func(){if recover()!=nil{println("ok")}}();second(301);first(301)}`},
		{"scalar", `func descend(n,stop int)int{
	if n<=0{return 0}
	if n==stop{panic(n)}
	v:=descend(n-1,stop)
	return v+1
}
func main(){
	defer func(){if recover()!=nil{println("ok")}}()
	v:=descend(500,0)
	if v==500{v=descend(500,3)}
	println("bad")
}`},
		{"tuple", `func pair(n int)(int,bool){
	if n<=0{return 42,true}
	if n==3{panic(1)}
	return pair(n-1)
}
func main(){
	x,ok:=1,false
	defer func(){if recover()!=nil&&x==42&&ok{println("ok")}}()
	x,ok=pair(2)
	x,ok=pair(5)
}`},
		{"implicit", `func quotient(n,d int)int{
	if n<=0{return 42/d}
	return quotient(n-1,d)
}
func main(){
	v:=0
	defer func(){if recover()!=nil&&v==42{println("ok")}}()
	v=quotient(32,1)
	v=quotient(32,0)
}`},
		{"defer order", `func mark(p *int,n int){*p=*p*10+n}
func walk(n int,p *int){
	if n<=0{panic(1)}
	defer mark(p,n)
	walk(n-1,p)
}
func main(){
	x:=0
	defer func(){if recover()!=nil&&x==1234{println("ok")}}()
	walk(4,&x)
}`},
		{"dynamic stack", `func descend(n int,p *int)int{
	if n<=0{panic(*p)}
	var a [128]int
	a[37]=n
	x:=descend(n-1,&a[37])
	return x+a[37]
}
func main(){
	x:=42
	defer func(){if recover()!=nil&&x==42{println("ok")}}()
	x=descend(400,&x)
}`},
		{"worker", `func fail(n uint){if n==0{panic(1)};fail(n-1)}
func run(){
	defer func(){if recover()!=nil{println("ok")}}()
	fail(300)
}
func worker(c chan int){run();c<-1}
func main(){c:=make(chan int);go worker(c);<-c}`},
		{"leaf failure", `func fail(){panic(42)}
func a(n int){if n<=0{return};b(n-1)}
func b(n int){if n<=0{return};if n==1{fail()};a(n-1)}
func main(){defer func(){if recover()!=nil{println("ok")}}();a(20)}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.src)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRecursiveUnwindReject(t *testing.T) {
	const guard = "defer func(){if recover()!=nil{println(\"ok\")}}();"
	const walk = "func walk(n int){if n<=0{panic(1)};walk(n-1)};"
	for _, tc := range []struct{ name, src string }{
		{"unprotected", walk + "func main(){walk(1);" + guard + "walk(2)}"},
		{"unused", walk + "func main(){" + guard + "}"},
		{"indirect", walk + "func main(){" + guard + "f:=walk;fp:=&f;(*fp)(2);walk(2)}"},
		{"delayed without local guard", walk + "func start(){defer walk(2)};func main(){" + guard + "start();walk(3)}"},
		{"mixed protection", walk + "func call(){walk(3)};func main(){call();" + guard + "walk(1)}"},
		{"no descent", "func walk(n int){if n<=0{panic(1)};walk(n)};func main(){" + guard + "walk(2)}"},
		{"mutation", "func walk(n int){if n<=0{panic(1)};n++;walk(n-1)};func main(){" + guard + "walk(2)}"},
		{"cycle", "func a(n int){if n<=0{panic(1)};b(n)};func b(n int){if n<=0{return};a(n)};func main(){" + guard + "a(1)}"},
		{"exposed", "func Walk(n int){if n<=0{panic(1)};Walk(n-1)};func main(){" + guard + "Walk(1)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.src)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}
