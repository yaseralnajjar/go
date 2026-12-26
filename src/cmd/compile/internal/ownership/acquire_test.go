// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestFallibleAcquisition(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func cell(n int)*int{
	p:=new(int)
	*p=n
	if n==0{panic(1)}
	return p
}
func nested(n int)*int{
	p:=cell(n)
	*p++
	return p
}
func initCell(n int)*int{p:=new(int);*p=n;return p}
func run(fail int)(status int){
	p,q,r:=initCell(1),initCell(2),initCell(3)
	defer func(){
		if recover()!=nil && *p==1 && *q==2 && *r==3 {status=42}
	}()
	p,q,r=cell(1-fail),nested(2-fail),cell(3-fail)
	if *p==1&&*q==3&&*r==3{status=23}
	return
}
func main(){
	if run(0)!=23||run(1)!=42||run(2)!=42||run(3)!=42{return}
	println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestFallibleShortCircuit(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
var calls int
func cell(n int)*int{
    calls++
    p:=new(int)
    if n==0{panic(1)}
    *p=n
    return p
}
func run(skip bool,n int)(status int){
    defer func(){if recover()!=nil{status=42}}()
    _=true || *cell(0)==0
    _=skip || *cell(n)==0
    return 1
}
func main(){
    if run(true,0)!=1||calls!=0{return}
    if run(false,1)!=1||calls!=1{return}
    if run(false,0)!=42||calls!=2{return}
    println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestFallibleUseRejections(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"discard in post", "for i:=0;i<1;cell(0){i++}"},
		{"indirect", "f:=cell;fp:=&f;p:=(*fp)(0);_=*p"},
		{"defer", "defer cell(0)"},
		{"conditional indirect call", "f:=cell;fp:=&f;_=true || *(*fp)(0)==0"},
		{"invalid alias", "p:=new(int);defer func(){if recover()!=nil{*p++}}();q:=cell(0);_=*q"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func cell(n int)*int{if n==0{panic(1)};return new(int)}
func main(){defer func(){if recover()!=nil{}}();`+tc.code+`}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v\n%s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want ownership rejection: %v\n%s", err, out)
			}
		})
	}
}
