// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const mapSource = `package main
type Empty struct{}
type Index map[string]int
func cell(n int)*int{p:=new(int);*p=n;return p}
func step(n *int,i int)int{*n=*n*10+i;return i}
func main(){`

func TestMapLiteral(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"end at delete", `k:=1;m:=map[int]*int{k:cell(42)};if p,ok:=m[k];ok{v:=*p;delete(m,k);if v==42&&len(m)==0{println("ok")}}`},
		{"end at replacement", `k:=1;m:=map[int]*int{k:cell(21)};if p:=m[k];p!=nil{v:=2**p;m[k]=cell(v)};if p,ok:=m[k];ok&&*p==42{println("ok")}`},
		{"end at clear", `k:=1;m:=map[int]*int{k:cell(42)};if p,ok:=m[k];ok&&len(m)==1&&*p==42{clear(m);if len(m)==0{println("ok")}}`},
		{"pointer key", `p:=cell(1);m:=map[*int]Empty{p:{}};if _,ok:=m[p];ok&&len(m)==1&&*p==1{println("ok")}`},
		{"empty", `m:=map[int]int{};m[3]=42;if m[3]==42{println("ok")}`},
		{"boolean", `m:=map[bool]int{true:42};if m[true]==42&&len(m)==1{println("ok")}`},
		{"named", `m:=Index{"a":41,"b":1};m["a"]++;if m["a"]==42&&m["b"]==1{println("ok")}`},
		{"if", `if m:=(Index{"a":42});m["a"]==42{println("ok")}`},
		{"loop", `n:=0;for i:=range 7{m:=map[int]int{0:i,1:i};n+=m[0]+m[1]};if n==42{println("ok")}`},
		{"order", `n:=0;m:=map[int]int{step(&n,1):step(&n,2),step(&n,3):step(&n,4)};if n==1234 && m[1]==2 && m[3]==4{println("ok")}`},
		{"colliding", `n:=0;m:=map[int]int{step(&n,1):step(&n,2),step(&n,1):step(&n,4)};if n==1214 && m[1]==4 && len(m)==1{println("ok")}`},
		{"owner", `k:=1;m:=map[int]*int{k:cell(4),1:cell(42)};if p,ok:=m[k];ok{if *p==42&&len(m)==1{println("ok")}}`},
		{"transfer", `k:="a";p:=cell(42);m:=map[string]*int{k:p};if q,ok:=m[k];ok{if *q==42{println("ok")}}`},
		{"integer set", `m:=map[int]struct{}{1:{},2:{}};delete(m,2);m[3]=struct{}{};_,a:=m[1];_,b:=m[2];_,c:=m[3];if a&&!b&&c&&len(m)==2{println("ok")}`},
		{"string set", `m:=map[string]Empty{"a":{},"":{}};v:=Empty{};m["b"]=v;_,a:=m["a"];_,b:=m["b"];clear(m);if a&&b&&len(m)==0{println("ok")}`},
		{"bool set", `m:=map[bool]Empty{true:{}};v,ok:=m[true];m[false]=v;_,b:=m[false];if ok&&b&&len(m)==2{println("ok")}`},
		{"effectful key", `n:=0;m:=map[int]Empty{step(&n,1):{}};_=m[step(&n,2)];_,b:=m[step(&n,1)];if b&&n==121{println("ok")}`},
		{"growth", `m:=map[int]Empty{};for i:=range 1024{m[i]=Empty{}};n:=0;for i:=range 1024{if _,ok:=m[i];ok{n++};delete(m,i)};if len(m)==0&&n==1024{println("ok")}`},
		{"float", `m:=map[uint8]float32{255:1.25};m[255]+=0.75;if m[255]==2{println("ok")}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", mapSource+tc.body+"}")
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestMapLiteralReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"backedge", `k:=1;m:=map[int]*int{k:cell(1)};if p,ok:=m[k];ok{for range 2{_=*p;delete(m,k)}}`},
		{"late reference", `k:=1;m:=map[int]*int{k:cell(1)};if p,ok:=m[k];ok{_=*p;clear(m);if k==1{_=*p}}`},
		{"length after clear", `k:=1;m:=map[int]*int{k:cell(1)};if p,ok:=m[k];ok{clear(m);if len(m)==0{_=*p}}`},
		{"moved owner", `k:=1;p:=cell(1);m:=map[int]*int{k:p};_=len(m);_=*p`},
		{"double move", `k:=1;p:=cell(1);m:=map[int]*int{k:p,2:p};_=len(m)`},
		{"borrow", `k:=1;x:=42;m:=map[int]*int{k:&x};_=len(m)`},
		{"aliased header", `m:=Index{"x":1};n:=m;for range m{clear(n)}`},
		{"replace", `m:=Index{"x":1};m=Index{"y":m["x"]};_=len(m)`},
		{"temporary pointer key", `m:=map[*int]Empty{cell(1):{}};_=len(m)`},
		{"read moved key", `p:=cell(1);q:=p;m:=map[int]Empty{*p:{}};_=len(m);_=*q`},
		{"stored pointer", `p:=cell(1);m:=map[int]struct{p *int}{1:{p}};_=len(m)`},
		{"nested", `m:=map[int]Index{1:{"x":1}};_=len(m)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", mapSource+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}
