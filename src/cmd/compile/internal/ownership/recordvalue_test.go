// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const valueTree = tree + `
type batch struct{ row [3]node; extra *int }
func report(v *int){if *v==3{println("pass")}}
`

func TestRecordValue(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"deferred leaf", `p:=new(batch)
p.row[0].data=cell(2)
defer report(p.row[0].data)
defer add(p.row[0].data)
p.row[0]=node{data:cell(7)}
if *p.row[0].data!=7{println("bad")}`},
		{"taken leaf", `p:=new(batch)
p.row[0].data=cell(2)
q:=p.row[0].data
p.row[0]=node{data:cell(7)}
add(q)
if *q==3 && *p.row[0].data==7{println("pass")}`},
		{"rotation", `p:=new(batch)
p.row[0].data=cell(2)
p.row[1].data=cell(3)
a:=node{data:cell(5)}
p.row[0],p.row[1],a=p.row[1],a,p.row[0]
if *p.row[0].data==3 && *p.row[1].data==5 && *a.data==2{println("pass")}`},
		{"recursive siblings", `p:=&node{left:&node{data:cell(3)},right:&node{data:cell(4)}}
p.left,p.right=p.right,p.left
if *p.left.data==4 && *p.right.data==3{println("pass")}`},
		{"zero destination", `var a [2]node
a[0].value=5
a[1],a[0]=a[0],a[1]
if a[0].value==0 && a[1].value==5{println("pass")}`},
		{"sparse array", `a:=[8]*int{2:cell(1),7:cell(9)}
b:=a
add(b[2])
if *b[2]+*b[7]==11{println("pass")}`},
		{"inline siblings", `p:=batch{row:[3]node{2:{value:1,data:cell(7)},0:{data:cell(8)}}}
v:=p.row[2]
p.row[1]=v
p.row[2]=node{value:*p.row[0].data,data:cell(9)}
if p.row[1].value+*p.row[1].data==p.row[2].value && *p.row[2].data==9{println("pass")}`},
		{"nested replacement", `a:=batch{row:[3]node{2:{left:&node{data:cell(5)}}}}
b:=batch{extra:cell(1)}
b=a
a=batch{extra:cell(*b.row[2].left.data)}
b=b
if *a.extra==5{println("pass")}`},
		{"implicit zero", `p:=new(batch)
v:=p.row[2]
v.data=cell(4)
if v.value==0 && *v.data==4{println("pass")}`},
		{"per iteration", `s:=0
for i:=range 10{
 a:=node{value:i,data:cell(i)}
 b:=a
 s+=b.value+*b.data
}
if s==90{println("pass")}`},
		{"slice field", `type buffer struct{data []int}
p:=buffer{data:make([]int,1,2)}
p.data[0]=12
q:=p
q.data=append(q.data,3)
q.data=append(q.data,4)
if q.data[0]+q.data[1]+q.data[2]==19{println("pass")}`},
		{"partial", `var a batch
if !condition(){a.extra=cell(7)}
b:=a
b.extra=cell(6)
if *b.extra==6{println("pass")}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", valueTree+"func main(){"+tc.body+"}")
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestRecordValueReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"aliased rotation", "q:=&p.row[0].value;p.row[0],p.row[1]=p.row[1],p.row[0];add(q)"},
		{"duplicate source", "p.row[0],p.row[1]=p.row[0],p.row[0];add(p.row[1].data)"},
		{"overwritten value", "p.row[1].data=cell(3);p.row[0],p.row[0]=p.row[1],p.row[0];add(p.row[1].data)"},
		{"swap with ancestor", "v:=&node{left:&node{data:cell(2)}};v,v.left=v.left,v;add(v.data)"},
		{"unproved index", "i:=0;add(&i);p.row[0],p.row[i]=p.row[i],p.row[0];_=p.row[0].value"},
		{"old scalar", "v:=p.row[0];_=v.value;_=p.row[0].value"},
		{"old owner", "v:=p.row[0];add(v.data);add(p.row[0].data)"},
		{"double", "a:=p.row[0];b:=p.row[0];add(a.data);add(b.data)"},
		{"conditional", "if condition(){p.row[1]=p.row[0]};add(p.row[0].data)"},
		{"reinitialize moved", "v:=p.row[0];p.row[0]=node{value:p.row[0].value};add(v.data)"},
		{"address source", "q:=&p.row[0].value;v:=p.row[0];v.value++;add(q)"},
		{"address destination", "q:=&p.row[1].value;p.row[1]=p.row[0];add(q)"},
		{"address replacement", "q:=&p.row[0].value;p.row[0]=node{value:7};add(q)"},
		{"deferred loan", "defer add(p.row[0].data);p.row[0]=node{data:cell(7)};v:=p.row[0];add(p.row[0].data);add(v.data)"},
		{"cycle", "a:=node{left:&node{data:cell(1)}};a.left.left=&a;add(a.left.data)"},
		{"hidden reuse", "a:=p.row[0];_=a.value;func(){_=p.row[0].value}()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", valueTree+"func main(){p:=new(batch);p.row[0].data=cell(2);"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}
