// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestReturnedClosure(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func pair(x,y int)func(int)int {
	return func(step int)int{
		y+=step
		x++
		return 10*x+y
	}
}
func seq(x *int)int{*x++;return *x}
func main(){
	i:=0
	f:=pair(seq(&i),seq(&i))
	g:=pair(4,0)
	if i!=2||f(2)!=24||g(1)!=51||f(3)!=37{return}
	for range 3{g(2)}
	if g(1)==98{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestClosureEnvironment(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
type Count int
func counter(v Count, _ int) func(bool)Count {
	return func(next bool) Count {if next{v++};return v}
}
func Run(x Count) Count{
	f:=counter(x,0)
	g:=counter(x,1)
	f(true)
	g(true)
	return f(true)-g(false)
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	for i:=range 50000{
		if leaf.Run(leaf.Count(i))!=1{return}
	}
	println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestReturnedClosureRejections(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"copy", "f:=counter(1);g:=f;_=g()"},
		{"go", "f:=counter(1);go f()"},
		{"captured", "f:=counter(1);g:=func()int{return f()};_=g()"},
		{"mutable factory", "c:=counter;p:=&c;f:=(*p)(1);_=f()"},
		{"address", "f:=counter(1);_= &f"},
		{"reassign", "f:=counter(1);f=counter(2);_=f()"},
		{"inside loop", "for range 2{f:=counter(1);_=f()}"},
		{"indirect", "_=counter(0)()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func counter(x int)func()int{return func()int{x++;return x}}
func main(){`+tc.body+`}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v\n%s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected checked rejection: %v\n%s", err, out)
				}
			}
		})
	}
}

func TestDeferredEnvironment(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func logger(state int)func(int){
	return func(delta int){
		state+=delta
		if state==9{println("first")}
		if state==11{println("last")}
	}
}
func run(fail bool){
	f:=logger(1)
	defer func(){if recover()!=nil{println("caught")}}()
	n:=2
	defer f(n)
	n=4
	defer f(n)
	f(4)
	if fail{panic(1)}
}
func main(){run(false);run(true)}`)
	checkProfiles(t, dir, "first\nlast\nfirst\nlast\ncaught\n")
}

func TestReturnedLoans(t *testing.T) {
	for _, tc := range []struct{ name, factory, body string }{
		{"local", "func Bind(p *int)func(int)int{return func(i int)int{*p+=i;return *p}}",
			"x:=2;f:=Bind(&x);if f(2)!=4||f(3)!=7||x!=7{return}"},
		{"owner", "func Bind(p *int)func(int)int{return func(i int)int{*p+=i;return *p}}",
			"p:=new(int);f:=Bind(p);for range 5{f(2)};*p++;if *p!=11{return}"},
		{"slice", "func Bind(b []byte)func(byte)byte{return func(i byte)byte{if len(b)==0{return 0};b[0]+=i;return b[0]}}",
			"b:=make([]byte,2);f:=Bind(b);b[0]++;if f(5)!=6||f(4)!=10||b[0]!=10{return}"},
		{"mixed", "func Bind(s string,x int,p *int)func()int{return func()int{x++;*p+=len(s);return x+*p}}",
			"p:=new(int);f:=Bind(\"foo\",2,p);if f()!=6||f()!=10||*p!=6{return}"},
		{"helper", "func add(p *int, i int)int{*p+=i;return *p};func Bind(p *int)func(int)int{return func(i int)int{return add(p,i)}}",
			"p:=new(int);f:=Bind(p);if f(1)!=1||f(2)!=3||*p!=3{return}"},
		{"order", "func Bind(x int, s string,y int,p *int)func()int{return func()int{*p+=len(s);return 100*x+10*y+*p}}",
			"i:=0;p:=new(int);f:=Bind(seq(&i),\"xx\",seq(&i),p);if i!=2||f()!=122||f()!=124||*p!=4{return}"},
		{"state", "func Bind(v int)func()int{return func()int{v++;return v}}",
			"f:=Bind(1);g:=Bind(4);if f()!=2||g()!=5||f()!=3||g()!=6{return}"},
		{"heapSlice", "func Bind(b []byte)func()byte{return func()byte{if len(b)==0{return 0};b[len(b)-1]++;return b[len(b)-1]}}",
			"b:=make([]byte,65537);f:=Bind(b);if f()!=1||f()!=2||b[65536]!=2{return}"},
		{"snapshot", "func Bind(s string)func()int{return func()int{return len(s)}}",
			"b:=make([]byte,65537);s:=string(b);f:=Bind(s);if f()!=65537{return}"},
	} {
		for _, imported := range []bool{false, true} {
			name, prefix, body := tc.name, "", tc.body
			if imported {
				name += "/import"
				prefix = "import \"example.org/check/leaf\"\n"
				body = strings.ReplaceAll(body, "Bind(", "leaf.Bind(")
			} else {
				prefix = tc.factory + "\n"
			}
			t.Run(name, func(t *testing.T) {
				dir := setup(t)
				if imported {
					write(t, dir, "leaf/leaf.go", "package leaf\n"+tc.factory)
				}
				write(t, dir, "main.go", "package main\n"+prefix+"func seq(p *int)int{*p++;return *p}\nfunc main(){"+body+";println(\"pass\")}")
				checkProfiles(t, dir, "pass\n")
			})
		}
	}
}

func TestReturnedLoanRejections(t *testing.T) {
	const pointer = "func Bind(p *int)func(){return func(){*p++}}"
	const slice = "func Bind(p []byte)func(){return func(){if len(p)>0{p[0]++}}}"
	const text = "func Bind(s string)func(){return func(){println(s)}}"
	for _, tc := range []struct{ name, factory, body string }{
		{"pointerOrder", "func Bind(p *int)func()int{return func()int{*p++;return *p}}", "p:=cell();f:=leaf.Bind(p);_=*p+f()"},
		{"localOrder", "func Bind(p *int)func()int{return func()int{*p++;return *p}}", "x:=0;f:=leaf.Bind(&x);_=x+f()"},
		{"sliceOrder", "func Bind(s []byte)func()byte{return func()byte{if len(s)>0{s[0]++;return s[0]};return 0}}", "s:=make([]byte,1);f:=leaf.Bind(s);_=s[0]+f()"},
		{"send", pointer, "p:=cell();f:=leaf.Bind(p);c:=make(chan *int,1);c<-p;f()"},
		{"afterSend", pointer, "p:=cell();c:=make(chan *int,1);c<-p;f:=leaf.Bind(p);f()"},
		{"branch", pointer, "p:=cell();f:=leaf.Bind(p);if *p==0{*p++};f()"},
		{"backedge", pointer, "p:=cell();f:=leaf.Bind(p);for range 3{f();*p++}"},
		{"go", pointer, "p:=cell();f:=leaf.Bind(p);go f()"},
		{"defer", pointer, "p:=cell();f:=leaf.Bind(p);defer f()"},
		{"transfer", pointer, "p:=cell();f:=leaf.Bind(p);q:=p;f();*q++"},
		{"rebind", pointer, "p:=cell();f:=leaf.Bind(p);p=cell();f();*p++"},
		{"argumentCall", pointer, "f:=leaf.Bind(cell());f()"},
		{"captured", pointer, "p:=cell();f:=leaf.Bind(p);g:=func(){f()};g()"},
		{"copy", pointer, "p:=cell();f:=leaf.Bind(p);g:=f;g()"},
		{"forward after move", pointer, "p:=cell();alias:=leaf.Bind;f:=alias(p);c:=make(chan *int,1);c<-p;f()"},
		{"twoMutators", "func Bind(a,b *int)func(){return func(){*a++;*b++}}", "p:=cell();f:=leaf.Bind(p,p);f()"},
		{"replace", "func Bind(p *int)func(){return func(){p=new(int)}}", "p:=cell();f:=leaf.Bind(p);f()"},
		{"overlap", "func Bind(a,b []byte)func(){return func(){if len(a)>0&&len(b)>0{a[0]++;b[0]++}}}", "b:=make([]byte,2);f:=leaf.Bind(b,b);f()"},
		{"grow", slice, "b:=make([]byte,1);f:=leaf.Bind(b);b=append(b,1);f()"},
		{"reslice", "func Bind(s []byte)func(){return func(){if len(s)>0{s=s[1:]}}}", "s:=make([]byte,1);f:=leaf.Bind(s);f()"},
		{"concat", text, "s:=string(make([]byte,1));f:=leaf.Bind(s);s+=s;f()"},
		{"update", "func Bind(s string)func(){return func(){s+=s}}", "f:=leaf.Bind(\"a\");f()"},
		{"address", "func Bind(s string)func(){return func(){_= &s}}", "f:=leaf.Bind(\"a\");f()"},
		{"substring", text, "s:=\"text\";f:=leaf.Bind(s[step():]);f()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", "package leaf\n"+tc.factory)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func cell()*int{return new(int)}
func step()int{println("step");return 1}
func main(){`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}
