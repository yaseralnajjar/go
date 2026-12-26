// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestRecordScope(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"if init", `if p:=(&node{data:cell(42)});yes{return *p.data}`},
		{"else init", `if p:=(&node{data:cell(42)});!yes{return 1}else{return *p.data}`},
		{"switch init", `switch p:=(&node{data:cell(42)});*p.data{case 42:return *p.data}`},
		{"loop init", `for p:=(&node{data:cell(39)});*p.data<43;*p.data++{if *p.data==42{return *p.data}}`},
		{"nested", `outer:=&node{value:42};if yes{p:=&node{data:cell(outer.value)};return *p.data}`},
		{"zero", `for i:=range 12{var n node;if n.value!=0{return 0};n.value=i+1;n.data=cell(i);if *n.data!=i{return 0}};return 42`},
		{"move", `if yes{p:=&node{left:&node{data:cell(42)}};p.right=p.left;q:=p.right;return *q.data}`},
		{"repeated move", `for i:=range 43{p:=new(node);p.left=&node{data:cell(i)};q:=p.left;if i<42{continue};return *q.data}`},
		{"outer update", `outer:=&node{data:cell(0)};for i:=range 6{p:=&node{value:7};outer.data=cell(*outer.data+p.value);p.data=cell(i)};return *outer.data`},
		{"arrays", `if yes{a:=[3]*node{2:&node{data:cell(21)},0:&node{data:cell(21)}};return *a[0].data+*a[2].data}`},
		{"siblings", `sum:=0;for i:=range 4{if i<2{n:=&node{data:cell(10)};sum+=*n.data}else{n:=&node{data:cell(11)};sum+=*n.data}};return sum`},
		{"switch", `switch yes{case true:n:=&node{data:cell(42)};return *n.data}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", tree+"func run(yes bool)int{"+tc.body+`;return 0}
func main(){if run(true)==42{println("pass")}}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestRecordFactoryScope(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"if init", `if p:=leaf.New();len(p.Data)==3{p.Data[0]=42;return int(p.Data[0])}`},
		{"switch init", `switch p:=leaf.New();len(p.Data){case 3:p.Data[0]=42;return int(p.Data[0])}`},
		{"loop init", `for p:=leaf.New();p.Data[0]<43;p.Data[0]++{if p.Data[0]==42{return 42}}`},
		{"branch", `if yes{p:=leaf.New();p.Data[2]=42;return int(p.Data[2])}`},
		{"loop", `for i:=range 43{p:=leaf.New();if p.ID!=0||p.Data[0]!=0{return 0};p.Data[0]=byte(i);p.ID=i;if i==42{return int(p.Data[0])}}`},
		{"projection", `b:=leaf.New().Data;b[0]=42;return int(b[0])`},
		{"len", `if len(leaf.New().Data)==3{return 42}`},
		{"cap", `if cap(leaf.More().Extra)==4097{return 42}`},
		{"discard", `leaf.New();_=leaf.More();return 42`},
		{"index", `if leaf.New().Data[1]==0{return 42}`},
		{"nested discard", `if yes{for range 5{leaf.New();_=leaf.More()};return 42}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/item.go", recordFactory)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(yes bool)int{`+tc.body+`;return 0}
func main(){if run(true)==42{println("pass")}}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestRecordScopeReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"conditional entry", `p:=&node{data:cell(1)};if yes{q:=p;_=*q.data};_=*p.data`},
		{"conditional exit", `p:=new(node);if yes{q:=&node{data:cell(1)};p.left=q};_=*p.left.data`},
		{"backedge", `p:=&node{left:&node{data:cell(1)}};for range 2{q:=p.left;_=*q.data}`},
		{"read after move", `if yes{p:=&node{data:cell(1)};q:=p;_=*q.data;_=*p.data}`},
		{"capture", `if yes{p:=&node{data:cell(1)};f:=func()int{return *p.data};_=f()}`},
		{"self", `for range 2{p:=&node{data:cell(1)};p.left=p}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", tree+"func run(yes bool){"+tc.body+`}
func main(){run(true)}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, args := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, args...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected ownership rejection: %v %s", err, out)
				}
			}
		})
	}
}
