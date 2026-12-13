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
