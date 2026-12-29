// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestStaticCell(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"zero", `var count=new(int)
func init(){*count=40}
func add(n int){*count+=n}
func main(){add(2);if *count==42{println("ok")}}`},
		{"alias", `var p=new(int);func main(){q:=p;*q=42;if *p==42{println("ok")}}`},
		{"field borrow", `type R struct{X int};var p=&R{42};func main(){q:=&p.X;if *q==42{println("ok")}}`},
		{"nested field", `type V struct{X int};type R struct{v V};var p=new(R)
func main(){q:=&p.v.X;*q+=42;if p.v.X==42{println("ok")}}`},
		{"variable index", `var p=new([2]int{1,2});func main(){i:=1;q:=&p[i];if *q==2{println("ok")}}`},
		{"table element", `var p=new([2]int{1,2});func main(){q:=&p[0];if *q==1{println("ok")}}`},
		{"literal", `var count=new(41)
var after=*count+1
func main(){*count=1;if after==42&&*count==1{println("ok")}}`},
		{"record", `type record struct{value int; live bool}
var item=&record{41,true}
func main(){item.value++;if item.live&&item.value==42{println("ok")}}`},
		{"two", `var left=new(10)
var right=new(32)
func main(){*left,*right=*right,*left;if *left==32&&*right==10{println("ok")}}`},
		{"record value", `type R struct{X int}
var p=new(R{X:40})
func init(){p.X++}
func main(){p.X++;if p.X==42{println("ok")}}`},
		{"table", `var data=&[3]int{1:2,2:40}
func main(){if data[0]==0&&data[1]+(*data)[2]==42{println("ok")}}`},
		{"table value", `var data=new([2]int{1,41})
func main(){if data[0]+data[1]==42{println("ok")}}`},
		{"table worker", `type R struct{val int}
var data=&[2]R{{42},{}}
func worker(c chan int){c<-data[0].val}
func main(){c:=make(chan int);go worker(c);x:=<-c;if x==42{println("ok")}}`},
		{"publish", `type label struct{value int}
var item=&label{value:42}
func send(c chan int){c<-item.value}
func main(){c:=make(chan int);go send(c);x:=<-c;if x==42{println("ok")}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.source)
			checkProfiles(t, dir, "ok\n")
			checkNoAllocations(t, dir, []byte("ok\n"))
		})
	}
}

func TestStaticCellImport(t *testing.T) {
	dir := setup(t)
	write(t, dir, "counter/value.go", `package counter
type cfg struct{ X int }
var limit=&cfg{X:41}
func init(){limit.X++}
func Value()int{return limit.X}`)
	write(t, dir, "main.go", `package main
import "example.org/check/counter"
func worker(c chan int){c<-counter.Value()}
func main(){c:=make(chan int);go worker(c);i:=<-c;if i==42{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
	checkNoAllocations(t, dir, []byte("ok\n"))
}

func TestStaticCellReject(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"table write", `var p=&[2]int{1,2};func main(){p[1]=4;println(p[1])}`},
		{"table slice", `var p=&[2]int{1,2};func main(){q:=p[:];println(q[1])}`},
		{"table update", `var p=new([2]int{1,2});func main(){q:=&p[0];*q=1;println(*q)}`},
		{"unproved index", `var p=new([2]int{1,2});func get(i int)int{q:=&p[i];return *q};func main(){println(get(2))}`},
		{"alias replacement", `var p=new(42);func main(){q:=p;q=new(1);println(*q)}`},
		{"pointer argument", `var p=new(42);func use(q *int){println(*q)};func main(){q:=p;use(q)}`},
		{"field return", `type R struct{x int};var p=new(R)
func ptr()*int{q:=&p.x;return q};func main(){q:=ptr();println(*q)}`},
		{"alias view", `type R struct{a [2]int};var p=new(R)
func main(){q:=&p.a;s:=q[:];println(s[1])}`},
		{"computed field", `type R struct{X int};func calc()int{println(1);return 2};var p=new(R{calc()});func main(){println(p.X)}`},
		{"exported", `var Count=new(1);func main(){println(*Count)}`},
		{"address", `var p=new(int);func main(){q:=&p;println(**q)}`},
		{"nullable replacement", `var p=new(int);func main(){p=nil;println(*p)}`},
		{"array view", `type R struct{a [2]int};var p=&R{[2]int{42,1}};func main(){s:=p.a[:];println(s[0])}`},
		{"closure alias", `var p=new(42);func main(){q:=p;f:=func()int{return *q};println(f())}`},
		{"receiver pointer", `type R struct{x int};func (r *R)value()int{return r.x};var p=&R{42};func main(){println(p.value())}`},
		{"indirect nullable replacement", `var p=new(42);func replace(){p=nil};func main(){replace();println(*p)}`},
		{"initializer argument", `func seed()int{println(1);return 42};var p=new(seed());func main(){println(*p)}`},
		{"nil test", `var p=new(int);func main(){if p!=nil{println(*p)}}`},
		{"publish write", `var p=new(42)
func send(c chan int){c<-*p}
func main(){*p=8;c:=make(chan int);go send(c);println(<-c)}`},
		{"worker write", `var p=new(42)
func send(c chan int){*p=1;c<-*p}
func main(){c:=make(chan int);go send(c);println(<-c)}`},
		{"early effect", `func early()int{println("early");return 1}
var value=early()
var p=new(42)
func main(){println(*p)}`},
		{"retained", `var p=new(42);func hold()*int{return p};func main(){q:=hold();println(*q)}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.source)
			rejectProfiles(t, dir)
		})
	}
}

func TestStaticCellPublication(t *testing.T) {
	for _, tc := range []struct{ name, decl, use string }{
		{"worker write", "func Value()int{*slot++;return *slot}", ""},
		{"ordinary write", "func Value()int{return *slot};func Change(){*slot=0}", "store.Change()"},
		{"deferred write", "func Value()int{return *slot};func Change(){*slot=0}", "defer store.Change()"},
		{"alias write", "func Value()int{q:=slot;return *q};func Change(){p:=slot;*p=0}", "store.Change()"},
		{"alias return", "func Value()int{return *slot};func Ptr()*int{return slot}", "p:=store.Ptr();*p=0"},
		{"generic alias", "func Value()int{return *slot};func Ptr[T any](v T)*int{return slot}", "p:=store.Ptr(1);*p=0"},
		{"generic write", "func Value()int{return *slot};func Change[T any](v T){*slot=0}", "store.Change(1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "store/state.go", "package store\nvar slot=new(42)\n"+tc.decl)
			write(t, dir, "main.go", `package main
import "example.org/check/store"
func worker(c chan int){c<-store.Value()}
func main(){
 `+tc.use+`
 c:=make(chan int)
 go worker(c)
 println(<-c)
}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestStaticVersionReplacement(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"replace", `var p=new(int);func main(){p=new(int);println(*p)}`},
		{"indirect replacement", `var p=new(42);func replace(){p=new(0)};func main(){replace();println(*p)}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.source)
			checkProfiles(t, dir, "0\n")
			checkNoAllocations(t, dir, []byte("0\n"))
		})
	}
}
