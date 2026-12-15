// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestRecordAssignment(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"shift", `a:=node{data:cell(1)}
b:=node{data:cell(2)}
c:=node{data:cell(3)}
a,b=b,c
if *a.data==2 && *b.data==3{println("pass")}`},
		{"displaced parent", `p:=&node{data:cell(1),left:&node{data:cell(2)}}
q:=&node{data:cell(3),left:&node{data:cell(4)}}
r:=&node{data:cell(5)}
p,p.left=q,r
if *p.data==3 && *p.left.data==4{println("pass")}`},
		{"moved parent", `p:=&node{data:cell(1),left:&node{data:cell(2)}}
q:=&node{data:cell(3),left:&node{data:cell(4)}}
r:=&node{data:cell(5)}
old:=&node{data:cell(6)}
old,p,p.left=p,q,r
if *p.data==3 && *p.left.data==4 && *old.data==1 && *old.left.data==5{println("pass")}`},
		{"new child", `p:=&node{data:cell(1)}
q:=&node{data:cell(2)}
r:=&node{data:cell(3)}
old:=new(node)
p.left,old,p=r,p,q
if *p.data==2 && *old.left.data==3{println("pass")}`},
		{"extract before drop", `p:=&node{data:cell(1),left:&node{data:cell(2)}}
q:=&node{data:cell(3)}
r:=&node{data:cell(4)}
p,r=q,p.left
if *p.data==3 && *r.data==2{println("pass")}`},
		{"arrays", `v:=[4]node{{data:cell(1)},{data:cell(2)},{data:cell(3)},{data:cell(4)}}
v[0],v[1]=v[2],v[3]
if *v[0].data==3 && *v[1].data==4{println("pass")}`},
		{"nested", `p:=&node{left:&node{data:cell(1)}}
q:=&node{left:&node{data:cell(2)}}
r:=&node{data:cell(3)}
s:=&node{data:cell(4)}
p,p.left.right,q.left=q,r,s
if *p.left.data==4{println("pass")}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", tree+"func main(){"+tc.body+"}")
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestRecordAssignmentReject(t *testing.T) {
	const prelude = `
func main(){
 p:=&node{data:cell(1),left:&node{data:cell(2)}}
 q:=&node{data:cell(3)}
 r:=&node{data:cell(4)}
 _=*r.data
 _=*q.data
 _=*p.data
`
	for _, tc := range []struct{ name, body string }{
		{"cycle", "p.right,q.left=q,p"},
		{"joint cycle", "p.right,q.left,r.right=q,r,p"},
		{"deep cycle", "p.left.left,q.right=q,p"},
		{"self cycle", "p.left.right,q=p,r"},
		{"ancestor source", "q,r=p,p.left"},
		{"moved root", "p,p.left=q,r;add(q.data)"},
		{"moved child", "p,p.left=q,r;add(r.data)"},
		{"duplicate incoming", "p,p.left=q,q"},
		{"duplicate target", "p.left,p.left=q,r"},
		{"unknown receiver", "var x *node;x.left,p=q,r"},
		{"inline overlap", "v:=node{data:cell(1)};w:=node{data:cell(2)};v,v.left=w,q"},
		{"addressed copy", "v:=node{data:cell(1)};w:=node{data:cell(2)};n:=&v.value;v,q=w,r;add(n)"},
		{"registered borrow", "defer add(p.left.data);p,p.left=q,r"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", tree+prelude+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestGenericRecordAssignment(t *testing.T) {
	dir := setup(t)
	write(t, dir, "tree/tree.go", `package tree
type node[T ~int | ~uint8] struct{ p *T; next *node[T] }
func Shift[T ~int | ~uint8](x T) bool {
	a:=&node[T]{p:new(x),next:&node[T]{p:new(x+1)}}
	b:=&node[T]{p:new(x+2)}
	c:=&node[T]{p:new(x+3)}
	saved:=new(node[T])
	saved,a,a.next=a,b,c
	return *saved.p==x && *saved.next.p==x+3 && *a.p==x+2
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/tree"
type byteKey uint8
func main(){if tree.Shift(40) && tree.Shift(byteKey(255)){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}
