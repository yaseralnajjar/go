// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestMapRange(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"empty", `m:=map[int]int{};n:=0;for range m{n++};if n==0{println("ok")}`},
		{"integer", `m:=map[int]int{-1:1,3:39};n:=0;for k,v:=range m{n+=k+v};if n==42{println("ok")}`},
		{"bool", `type B bool;m:=map[B]int{true:42};n:=0;for k,v:=range m{if !k{n++;continue};n+=v};if n==42{println("ok")}`},
		{"sparse", `m:=make(map[int]int);for i:=range 1025{m[i-512]=i};for i:=range 1025{if i%3!=0{delete(m,i-512)}};m[9999]=77;n:=0;for k,v:=range m{if v==m[k]&&(k+512==v||k==9999){n++}};if n==343{println("ok")}`},
		{"float", `type F float32;m:=map[int8]F{-128:1.25,127:40.75};var f F;for _,v:=range m{f+=v};if f==42{println("ok")}`},
		{"word", `m:=map[uint64]bool{0:false,1<<64-1:true};n:=0;for k,v:=range m{if (k==0&&!v)||(k==1<<64-1&&v){n++}};if n==2{println("ok")}`},
		{"string", `s:="abc";m:=Index{s:40,"":2};n:=0;for k,v:=range m{if len(k)==0 || k=="abc"{n+=v}};if n==42{println("ok")}`},
		{"borrow", `s:="key";m:=Index{s:42};b:=Index{};for k:=range m{b[k]=m[k]};clear(m);if b[s]==42{println("ok")}`},
		{"key view", `s:="key";m:=Index{s:42};for k:=range m{a:=k;if len(a)>=1{b:=a[1:];if b=="ey"{println("ok")}}}`},
		{"key copy", `s:="abc";m:=Index{s:42};b:=make([]byte,3);for k:=range m{if copy(b,k)==3&&b[1]=='b'{println("ok")}}`},
		{"rune loop", `s:="hé";m:=Index{s:42};n:=0;for k:=range m{for range k{n++}};if n==2{println("ok")}`},
		{"named string", `type S string;m:=map[S]int{"ok":1};for k:=range m{println(k)}`},
		{"set", `m:=map[int]Empty{10:{},32:{}};b:=map[int]Empty{};n:=0;for k,v:=range m{b[k]=v;n+=k};if len(b)==2&&n==42{println("ok")}`},
		{"nested", `m:=map[int]int{1:10,2:11};n:=0;for range m{for _,v:=range m{n+=v}};if n==42{println("ok")}`},
		{"reset", `m:=map[int]int{1:7,2:7};n:=0;for range 3{for _,v:=range m{n+=v}};if n==42{println("ok")}`},
		{"break", `m:=Index{"a":1,"b":2};n:=0;for k:=range m{n+=len(m)+len(k);break};clear(m);if n==3{println("ok")}`},
		{"continue", `m:=map[bool]Empty{true:{},false:{}};n:=0;for k:=range m{if !k{continue};n++};if n==1{println("ok")}`},
		{"pointer", `m:=map[int]*int{1:cell(20),2:cell(19)};for k,p:=range m{*p+=k};n:=0;for _,p:=range m{n+=*p};if n==42{println("ok")}`},
		{"pointer string", `s:="a";m:=map[string]*int{s:cell(41)};for k,p:=range m{*p+=len(k)};if v,ok:=m[s];ok&&*v==42{println("ok")}`},
		{"pointer bool", `m:=map[bool]*int{true:cell(42)};for k,p:=range m{if k&&*p==42{println("ok")}}`},
		{"pointer growth", `m:=map[int]*int{};for k:=range 513{m[k]=cell(k)};delete(m,0);n:=0;for k,p:=range m{if k==*p{n++}};if n==512{println("ok")}`},
		{"pointer record", `type Pair struct{X,Y int};m:=map[int]*Pair{1:new(Pair)};for _,p:=range m{p.X=41;p.Y=p.X+1};for _,p:=range m{if p.Y==42{println("ok")}}`},
		{"early return", `m:=Index{"ok":42};for k:=range m{println(k);return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", mapSource+tc.body+"}")
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestMapRangeReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"clear", `m:=Index{};for range m{clear(m)}`},
		{"replace", `m:=Index{};for k,v:=range m{m[k]=v}`},
		{"increment", `m:=Index{};for k:=range m{m[k]++}`},
		{"nested", `m:=Index{};for range m{for range 3{delete(m,"x")}}`},
		{"nested clear", `m:=Index{};for range m{for k:=range m{delete(m,k)}}`},
		{"extra statement", `m:=Index{};for k:=range m{delete(m,k);println(k)}`},
		{"transformed key", `m:=Index{};for k:=range m{delete(m,k[:])}`},
		{"grow", `m:=map[int]int{};for range m{for i:=range 16{m[i]=i}}`},
		{"key variable", `m:=Index{};var k string;for k=range m{};println(k)`},
		{"key alias", `m:=Index{};var s string;for k:=range m{s=k};clear(m);println(s)`},
		{"key substring", `m:=Index{};var s string;for k:=range m{s=k[:]};println(s)`},
		{"key indirect alias", `m:=Index{};var s string;for k:=range m{a:=k;b:=a[:];s=b};clear(m);println(s)`},
		{"key defer", `m:=Index{};for k:=range m{defer println(k)}`},
		{"key capture", `m:=Index{};for k:=range m{defer func(){println(k)}()}`},
		{"key address", `m:=Index{};for k:=range m{p:=&k;println(*p)}`},
		{"key assign", `m:=Index{};for k:=range m{k="ok";println(k)}`},
		{"pointer retain", `m:=map[int]*int{};var q *int;for _,p:=range m{q=p};clear(m);_=*q`},
		{"pointer transfer", `m:=map[int]*int{};b:=map[int]*int{};for k,p:=range m{b[k]=p}`},
		{"pointer replace", `m:=map[int]*int{};for k,p:=range m{*p++;m[k]=cell(42)}`},
		{"pointer alias", `m:=map[int]*int{};for k,p:=range m{if q,ok:=m[k];ok{*q+=*p}}`},
		{"pointer capture", `m:=map[int]*int{};for _,p:=range m{defer func(){*p++}()}`},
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

func TestGenericMapRange(t *testing.T) {
	dir := setup(t)
	write(t, dir, "table/table.go", `package table
func Pick[K ~int8|~uint64|~bool|~string,V ~int|~float32](key K, value V)V{
	m:=map[K]V{key:value}
	for k,v:=range m{if k==key{return v}}
	return 0
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/table"
func main(){
	if table.Pick(int8(-1),42)==42&&table.Pick(uint64(1<<64-1),float32(42))==42&&table.Pick(true,42)==42&&table.Pick("k",42)==42{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestMapRangeKeyLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Size(s string) int {return len(s)}
func Choose(a,b string)string{if len(a)>0{return a};return b}
`)
	const prefix = `package main
import "example.org/check/leaf"
func main(){
	s:="key"
	m:=map[string]int{s:39}
`
	write(t, dir, "main.go", prefix+`for k,v:=range m{a:=k;if v+leaf.Size(a)==42{println("ok")}}}`)
	checkProfiles(t, dir, "ok\n")
	write(t, dir, "main.go", prefix+`for k:=range m{a:=k;if leaf.Size(a)!=0{println(keep(a))}}}
func keep(s string)string{a:=s;return a}`)
	checkProfiles(t, dir, "key\n")
	for _, body := range []string{
		`var result string;for k:=range m{result=leaf.Choose(k,"")};clear(m);println(result)}`,
		`for k:=range m{a:=k;println(leaf.Choose("",a))}}`,
	} {
		write(t, dir, "main.go", prefix+body)
		if out, err := build(t, dir); err != nil {
			t.Fatalf("ordinary build: %v %s", err, out)
		}
		if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "borrowed map key") || strings.Contains(out, "internal compiler error") {
			t.Fatalf("want key lifetime rejection: %v %s", err, out)
		}
	}
}
