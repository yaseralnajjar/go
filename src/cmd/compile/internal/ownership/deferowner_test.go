// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestDeferredGeneration(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func cell(n int)*int{p:=new(int);*p=n;return p}
func expect(p *int,want int){if *p!=want{println("bad")}}
func check(n int){
	p:=cell(1)
	defer func(){if recover()!=nil{println("caught")}}()
	defer func(saved *int,final int){
		if *saved==1&&*p==final{println("first")}
	}(p,n)
	defer expect(p,1)
	if n==1{return}
	p=cell(2)
	if n==2{panic("early")}
	defer func(saved *int){if *saved==2&&*p==4{println("second")}}(p)
	p=cell(3)
	p=cell(*p+1)
	panic("late")
}
func conditional(take bool){
	p:=cell(1)
	if take {defer expect(p,1)}
	p=cell(2)
	if *p!=2{println("bad")}
}
func main(){
	check(1)
	check(2)
	check(4)
	conditional(true)
	conditional(false)
	println("pass")
}`)
	checkProfiles(t, dir, "first\nfirst\ncaught\nsecond\nfirst\ncaught\npass\n")
}

func TestDeferredBorrowParameter(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func consume(p []int,m map[int]int,fail bool)(v int){
	defer func(){
		if recover()!=nil{v=10}
		if len(p)>0{v+=p[0]+m[1]}
	}()
	if len(p)>0{
		defer func(){p[0]++;m[1]+=2}()
		p[0]=1
		m[1]=3
	}
	if fail{panic(1)}
	return 0
}
func main(){
	p:=make([]int,1)
	m:=make(map[int]int)
	q:=make([]int,0)
	if consume(p,m,false)==7&&consume(p,m,true)==17&&consume(q,m,false)==0&&m[1]==5&&p[0]==2{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestDeferredBindingReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"resliced", `p:=make([]int,2);defer func(){recover();println(p[1])}();p=p[:1]`},
		{"grown", `p:=make([]int,2);defer func(){recover();println(len(p))}();p=append(p,1)`},
		{"closure write", `p:=make([]int,2);defer func(){recover();println(p[1])}();defer func(){p=p[:0]}()`},
		{"body write", `p:=make([]int,2);defer func(){recover();p=p[:0];println(p[0])}()`},
		{"slice aliases", `p:=make([]int,1);defer func(q []int){recover();p[0]=q[0]}(p)`},
		{"map aliases", `m:=make(map[int]int);defer func(n map[int]int){recover();m[0]=n[0]}(m)`},
		{"map rebound", `m:=make(map[int]int);defer func(){recover();println(m[0])}();m=make(map[int]int)`},
		{"short lifetime", `defer func(){recover()}();{p:=make([]int,1);if len(p)>0{defer func(){if recover()!=nil{println(p[0])}}()}}`},
		{"one past", `p:=make([]int,1,8);defer func(){recover();println(p[1])}()`},
		{"address", `p:=make([]int,2);defer func(){recover();println(p[1])}();q:=&p;*q=p[:0]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc main(){"+tc.body+";panic(1)}")
			rejectProfiles(t, dir)
		})
	}
}

// Rewriting the inner recover before checking its arguments could
// silently route the panic to the outer handler.
func TestDeferredRecoveryOperand(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func value()int{return 7}
func main(){
	p:=make([]byte,1)
	defer func(){if recover()!=nil{println("outer")}}()
	defer func(k int){recover();println(len(p)+k)}(value())
	panic(1)
}`)
	rejectProfiles(t, dir)
}
