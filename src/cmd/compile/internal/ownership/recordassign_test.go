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
		{"repeat child", `p:=&node{left:&node{data:cell(1)}}
q:=&node{data:cell(2)}
r:=&node{data:cell(3)}
p.left,p.left=q,r
if *p.left.data==3{println("pass")}`},
		{"repeat root", `p:=&node{data:cell(1)}
q:=&node{data:cell(2)}
r:=&node{data:cell(3)}
p,p,p=q,r,p
if *p.data==1{println("pass")}`},
		{"repeat child under displaced parent", `p:=&node{data:cell(1)}
q:=&node{data:cell(2)}
r:=&node{data:cell(3)}
s:=&node{data:cell(4)}
old:=new(node)
old,p,p.left,p.left=p,q,r,s
if *old.left.data==4 && *p.data==2{println("pass")}`},
		{"repeat element", `v:=[3]node{{data:cell(1)},{data:cell(2)},{data:cell(3)}}
v[0],v[0]=v[1],v[2]
if *v[0].data==3{println("pass")}`},
		{"split", `p:=&node{data:cell(1),left:&node{data:cell(2)}}
q:=new(node)
r:=new(node)
q,r=p,p.left
if *q.data==1 && *r.data==2{println("pass")}`},
		{"split and refill", `p:=&node{data:cell(1),left:&node{data:cell(2)}}
q:=new(node)
r:=new(node)
r,q=p.left,p
q.left=&node{data:cell(3)}
if *q.left.data==3 && *r.data==2{println("pass")}`},
		{"split while replacing", `p:=&node{data:cell(1),left:&node{data:cell(2)}}
q:=new(node)
r:=new(node)
q,p.left,r=p,&node{data:cell(3)},p.left
if *q.left.data==3 && *r.data==2{println("pass")}`},
		{"split deep", `p:=&node{data:cell(1),left:&node{data:cell(2),right:&node{data:cell(3)}}}
a:=new(node)
b:=new(node)
c:=new(node)
a,b,c=p.left,p.left.right,p
if *a.data==2 && *b.data==3 && *c.data==1{println("pass")}`},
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
		{"extracted child", "q,r=p,p.left;add(q.left.data)"},
		{"extracted child scalar", "q,r=p,p.left;_=q.left.value"},
		{"extracted child twice", "q,r=p,p.left;u:=q.left;add(u.data)"},
		{"address of extracted child", "q,r=p,p.left;add(&q.left.value)"},
		{"extracted parent", "q,r=p,p.left;add(p.data)"},
		{"extracted alias", "q,r=p,p.left;r=q.left;add(r.data)"},
		{"split and cycle", "p.left,q=p,p.left"},
		{"split and duplicate", "q,r,p.left=p,p.left,p.left"},
		{"split under inline move", "v:=node{left:&node{data:cell(2)}};w:=node{data:cell(3)};w,q=v,v.left;add(w.data)"},
		{"moved root", "p,p.left=q,r;add(q.data)"},
		{"moved child", "p,p.left=q,r;add(r.data)"},
		{"duplicate incoming", "p,p.left=q,q"},
		{"use overwritten child", "p.left,p.left=q,r;add(q.data)"},
		{"repeat source and target", "p.left,p.left=q,q"},
		{"repeat retains cycle", "p.left,p.left=q,p"},
		{"repeat retains longer cycle", "p.left,q.left,p.left=r,p,q"},
		{"repeat with pending loan", "defer add(q.data);p.left,p.left=q,r;add(q.data)"},
		{"unknown receiver", "var x *node;x.left,p=q,r"},
		{"declare duplicate", "a,b:=p,p;add(a.data);add(b.data)"},
		{"declare stale", "a,b:=p,q;add(a.data);add(b.data);add(p.data)"},
		{"declare hole", "a,b:=p,p.left;add(b.data);add(a.left.data)"},
		{"redeclare stale", "defer add(p.data);p,old:=q,r;add(old.data);add(q.data)"},
		{"declare addressed", "v:=node{data:cell(1)};n:=&v.value;a,b:=v,p;add(a.data);add(b.data);add(n)"},
		{"conditional escape", "if true{a,b:=p,q;add(a.data);add(b.data)};add(p.data)"},
		{"inline stale source", "v:=node{data:cell(1)};w:=node{data:cell(2)};v,v.left=w,q;add(q.data)"},
		{"inline duplicate", "v:=node{data:cell(1)};w:=node{data:cell(2),left:q};v,v.left=w,w.left;add(w.data)"},
		{"inline moved child", "v:=node{data:cell(1),left:q};w:=node{data:cell(2)};w,r=v,v.left;add(w.left.data)"},
		{"inline stale destination", "v:=node{data:cell(1)};w:=node{data:cell(2)};w,v.left=v,q;add(w.left.data)"},
		{"addressed copy", "v:=node{data:cell(1)};w:=node{data:cell(2)};n:=&v.value;v,q=w,r;add(n)"},
		{"registered borrow", "defer add(p.left.data);p,p.left=q,r;add(r.data)"},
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

func TestRecordInitializerMoves(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"original leaves", `p:=&node{data:cell(11)}
q:=&node{data:cell(31)}
p,q=&node{data:cell(*q.data)},&node{data:cell(*p.data)}
if *p.data==31 && *q.data==11 {println("pass")}`},
		{"save parent", `old:=new(node)
p:=&node{data:cell(11),left:&node{data:cell(5)}}
old,p,p.left=p,&node{data:cell(31)},&node{data:cell(*p.left.data+1)}
if *p.data==31 && *old.left.data==6 && *old.data==11 {println("pass")}`},
		{"restore child", `p:=&node{left:&node{data:cell(11)}}
q:=&node{data:cell(31)}
p.left,q=&node{data:cell(31)},p.left
if *q.data==11 && *p.left.data==31 {println("pass")}`},
		{"repeat element", `v:=[2]node{{data:cell(1)},{data:cell(2)}}
v[0],v[0],v[1]=node{data:cell(0)},v[1],node{data:cell(*v[0].data+1)}
if *v[0].data==2 && *v[1].data==2 {println("pass")}`},
		{"empty", `p:=&node{data:cell(7)}
q:=&node{data:cell(12)}
p,q=new(node),&node{left:new(node)}
if p.value==0 && q.left.value==0{println("pass")}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", tree+"func main(){"+tc.body+"}")
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestRecordInitializerMoveReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"retained", "defer add(p.data);p,q=&node{},&node{};add(p.data)"},
		{"self edge", "p.left,q=p,new(node)"},
		{"cycle", "q.left,p.left,r=p,q,&node{}"},
		{"moved", "p,r=&node{},q;add(q.data)"},
		{"twice", "p,q,r=r,&node{},r"},
		{"missing", "p.left.left,q=&node{},new(node)"},
		{"mutable value", "a:=node{value:7};x:=&a.value;a,p=node{value:11},&node{};add(x)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", tree+`func main(){
 p:=&node{data:cell(1)}
 q:=&node{data:cell(2)}
 r:=&node{data:cell(3)}
 _=*p.data;_=*q.data;_=*r.data
 `+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestInlineTransfers(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"install then project", `v:=node{data:cell(1)}
w:=node{data:cell(2),left:&node{data:cell(3)}}
q:=&node{data:cell(4)}
v,v.left=w,q
if *v.data==2&&*v.left.data==4{println("pass")}`},
		{"project then install", `v:=node{data:cell(1)}
w:=node{data:cell(2),left:&node{data:cell(3)}}
q:=&node{data:cell(4)}
v.left,v=q,w
if *v.data==2&&*v.left.data==3{println("pass")}`},
		{"extract", `v:=node{data:cell(1),left:&node{data:cell(2)}}
w:=node{data:cell(3)}
q:=new(node)
w,q=v,v.left
if *w.data==1&&*q.data==2{println("pass")}`},
		{"restore", `v:=node{data:cell(1),left:&node{data:cell(2)}}
w:=node{data:cell(3)}
q:=new(node)
w,q,w.left=v,v.left,&node{data:cell(4)}
if *w.data==1&&*q.data==2&&*w.left.data==4{println("pass")}`},
		{"nested zero", `v:=batch{extra:cell(1)}
w:=batch{extra:cell(2)}
q:=&node{data:cell(4)}
v,v.row[1].left=w,q
if *v.extra==2&&*v.row[1].left.data==4&&v.row[1].value==0{println("pass")}`},
		{"snapshot through pointer", `v:=node{left:&node{data:cell(1)}}
w:=node{left:&node{right:&node{data:cell(2)}}}
p:=new(node)
q:=&node{data:cell(3)}
p,v,v.left.right=v.left,w,q
if *v.left.right.data==2&&*p.right.data==3{println("pass")}`},
		{"refill array", `a:=[3]node{{data:cell(1)},{data:cell(2)},{data:cell(3)}}
v:=a[0]
a[0],a[1]=a[1],a[2]
if *v.data==1&&*a[0].data==2&&*a[1].data==3{println("pass")}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", valueTree+"func main(){"+tc.body+"}")
			checkProfiles(t, dir, "pass\n")
		})
	}
}

// The generic body is instantiated by the importer. A pointer destination
// captures the original row even when the inline array is replaced before
// the store. A borrowed leaf of that row must keep its original identity.
func TestGenericInlineTransfers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "tree/tree.go", `package tree
type node[T ~int | ~uint8] struct {value *T;next *node[T]}
type batch[T ~int | ~uint8] struct{row [2]node[T]}
func Shift[T ~int | ~uint8](x T)bool{
 a:=batch[T]{row:[2]node[T]{1:{next:&node[T]{value:new(x)}}}}
 b:=batch[T]{row:[2]node[T]{1:{next:&node[T]{value:new(x+1)}}}}
 p,q:=new(node[T]),&node[T]{value:new(x+2)}
 saved:=a.row[1].next.value
 p,a,a.row[1].next.next=a.row[1].next,b,q
 *saved+=3
 return *p.value==x+3 && *p.next.value==x+2 && *a.row[1].next.value==x+1
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/tree"
type byteKey uint8
func main(){if tree.Shift(42)&&tree.Shift(byteKey(254)){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRecordDeclarations(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"bind and replace", `a,b:=node{data:cell(3),left:&node{data:cell(4)}},node{data:cell(7)}
old,a:=a,b
x,y:=old,old.left
if *a.data==7 && *x.data==3 && *y.data==4 {println("pass")}`},
		{"mixed order", `a,b:=&node{data:cell(1)},&node{data:cell(2)}
a,old,b,prev:=&node{data:cell(*b.data+1)},a,&node{data:cell(*a.data+3)},b
if *a.data==3 && *old.data==1 && *b.data==4 && *prev.data==2{println("pass")}`},
		{"array", `rows:=[3]node{{data:cell(2)},{data:cell(3)},{data:cell(5)}}
x,y:=rows[0],rows[2]
if *x.data+*y.data+*rows[1].data==10{println("pass")}`},
		{"nested scope", `a:=node{data:cell(1)}
if a,b:=(node{data:cell(*a.data+1)}),(&node{data:cell(*a.data+2)});*a.data+*b.data!=5{return}
if *a.data==1{println("pass")}`},
		{"repeat", `n:=0
for i:=0;i<4;i++{
 a,b:=node{data:cell(i)},node{data:cell(i+1)}
 a,old:=b,a
 n+=*a.data+*old.data
}
if n==16{println("pass")}`},
		{"init scope", `if a,b:=(&node{data:cell(1)}),(node{data:cell(2)});*a.data+*b.data==3{println("pass")}`},
		{"zero fields", `var a,b=node{data:cell(2)},node{data:cell(3)}
if a.value+b.value==0&&*b.data-*a.data==1{println("pass")}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", valueTree+"func main(){"+tc.body+"}")
			checkProfiles(t, dir, "pass\n")
		})
	}
}
