// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const tree = `package main
type node struct{ value int; left,right *node; data *int }
func condition()bool{return false}
func cell(x int)*int{p:=new(int);*p=x;return p}
func add(p *int){*p++}
`

func TestRecord(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", tree+`
func own(b bool)*int{
	p:=new(node)
	p.left=new(node)
	p.right=new(node)
	p.left.right=new(node)
	p.left.value=1
	add(&p.left.value)
	p.right.value=4
	p.left.right.value=p.left.value+p.right.value
	p.data=cell(p.value)
	p.left.data=cell(p.left.value)
	p.right.data=cell(p.right.value)
	p.left.right.data=new(int)
	*p.left.right.data=p.left.right.value
	for range 5{
		add(p.left.data)
		p.right.data=cell(*p.right.data+1)
	}
	if b{return p.left.data}
	p.data=cell(*p.right.data+*p.left.right.data)
	return p.data
}
func main(){
	p:=own(true)
	q:=own(false)
	if *p==7 && *q==15{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestRecordDeferredGeneration(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", tree+`
func check(x *int, want int){if *x==want{println("ok")}}
func main(){
	p:=new(node)
	p.data=cell(1)
	defer check(p.data,2)
	defer add(p.data)
	p.data=cell(3)
	defer check(p.data,3)
	if *p.data==3{println("replaced")}
}`)
	checkProfiles(t, dir, "replaced\nok\nok\n")
}

func TestRecordReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"cycle", "p.left=p"},
		{"uninitialized", "_=p.left.value"},
		{"nil leaf", "_=*p.data"},
		{"alias", "p.left=new(node);q:=p.left;q.value=1"},
		{"capture", "f:=func(){p.value++};f()"},
		{"hidden", "if condition(){p.left=new(node)};_=p.left.value"},
		{"conditional", "if condition(){p.data=cell(1)};_=*p.data"},
		{"replacement", "p.left=new(node);p.left.data=cell(1);p.left=new(node)"},
		{"transfer", "p.data=cell(1);c:=make(chan *int,1);c<-p.data;_=*p.data"},
		{"conditional pinned replacement", "p.data=cell(1);defer add(p.data);if condition(){p.data=cell(2)}"},
		{"conflict", "p.data=cell(1);q:=p.data;p.data=cell(2);add(q)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", tree+"func main(){p:=new(node);"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want ownership rejection: %v %s", err, out)
			}
		})
	}
}
