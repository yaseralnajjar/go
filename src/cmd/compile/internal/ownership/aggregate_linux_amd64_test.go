// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// A keyed literal evaluates calls in source order, independently of
// array index. Each successful element owns a mapping until unwinding.
func TestAggregatePartialDrop(t *testing.T) {
	for _, tc := range []struct{ name, items, events string }{
		{"first", "3:fail(),0:leaf.New(1),leaf.New(2)", "1 -1 write"},
		{"middle", "3:leaf.New(1),0:fail(),leaf.New(2)", "1 2 -2 -1 write"},
		{"last", "3:leaf.New(1),0:leaf.New(2),fail()", "1 2 -2 3 -3 -1 write"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type env struct { items [4]*leaf.Page }
func fail()*leaf.Page{
	p:=leaf.New(9)
	if p[0]==9{panic(1)}
	return p
}
func initItems(){
	x:=env{items:[4]*leaf.Page{`+tc.items+`}}
	if x.items[3][0]!=0 {println("bad")}
}
func main(){
	defer func(){if recover()!=nil{println("pass")}}()
	initItems()
}`)
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}

func TestOwnerJoinTrace(t *testing.T) {
	for _, tc := range []struct{ name, body, events string }{
		{"empty", "if b {box[0]=leaf.New(1)}", "write"},
		{"one", "if !b {box[0]=leaf.New(1)}", "1 -1 write"},
		{"replace", "if !b {box[0]=leaf.New(1)};box[0]=leaf.New(2)", "1 2 -1 -2 write"},
		{"moved", "if b {box[0]=leaf.New(1)}else{box[0]=leaf.New(2)};if !b{q:=leaf.New(9);q=box[0];_=q[0]};box[0]=leaf.New(3)", "1 2 -2 -1 3 -3 write"},
		{"rollback", "if !b {box[0]=leaf.New(1)};box[0]=fail()", "1 2 -2 -1 write"},
		{"rollback2", "if !b {box[0]=leaf.New(1)};box[0],box[0]=leaf.New(2),fail()", "1 2 3 -3 -2 -1 write"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func fail()*leaf.Page{
	p:=leaf.New(9)
	if p[0]==9{panic(1)}
	return p
}
func test(b bool){
	var box [1]*leaf.Page
	`+tc.body+`
	if b {box[0]=fail()}
	panic(1)
}
func main(){
	defer func(){if recover()!=nil{println("pass")}}()
	test(false)
}`)
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}

// Cancellation can land on either side of the first store. An empty
// cleanup slot must not release a pointer or force an allocation.
func TestPendingWorkerDrop(t *testing.T) {
	for _, tc := range []struct{ name, resume, events string }{
		{"before", "", "A B write -B -A"},
		{"after", "c<-1;if <-c!=7{return}", "A B 1 write -1 -B -A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func worker(c chan int) {
	var p *leaf.Page
	c<-1
	<-c
	p=leaf.New(7)
	c<-p[0]
	<-c
}
func main(){
	c:=make(chan int)
	go worker(c)
	<-c
	`+tc.resume+`
	println("pass")
}`)
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}

// Moving a branch leaves all of its drop slots intact. The second
// initialization at the vacated path acquires a different allocation.
func TestRecordSubtreeDrop(t *testing.T) {
	for _, tc := range []struct{ name, exit string }{
		{"return", "return"},
		{"unwind", "panic(1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type node struct{ next *node; data *leaf.Page }
func shift(){
	p:=&node{data:leaf.New(1),next:&node{data:leaf.New(2)}}
	child:=p.next
	p.next=&node{data:leaf.New(3)}
	var a [2]*node
	a[1]=child
	a[0]=p
	if a[1].data[0]+a[0].next.data[0]+a[0].data[0]!=6 {println("bad")}
	`+tc.exit+`
}
func main(){
	defer func(){if recover()!=nil{println("pass")}}()
	shift()
	println("pass")
}`)
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, "1 2 3 -3 -2 -1 write")
		})
	}
}

// A replacement sees all of the original fields until its last operand
// succeeds. The retirements before the print identify the displaced tree.
// A failed replacement unwinds the fields still live at that point.
// Fields with no remaining readers can die between operands.
func TestRecordReplacementTrace(t *testing.T) {
	for _, tc := range []struct{ name, body, events string }{
		{"inline taken leaf", `a:=[1]node{{a:leaf.New(3)}};q:=a[0].a;a[0]=node{b:leaf.New(4)};if q[0]==3 && a[0].b[0]==4{println("pass")}`, "1 2 -2 -1 3 4 write -4 -3"},
		{"rotation", `a:=[3]node{{a:leaf.New(3)},{a:leaf.New(4)},{a:leaf.New(5)}};a[0],a[1],a[2]=a[2],a[0],a[1];a[0]=node{};if a[1].a[0]==3{println("pass")}`, "1 2 -2 -1 3 4 -4 5 -5 write -3"},
		{"array move", `a:=[2]*leaf.Page{leaf.New(3),leaf.New(4)};b:=a;if b[1][0]==4{println("pass")}`, "1 2 -2 -1 3 -3 4 write -4"},
		{"inline displacement", `a:=[2]node{{a:leaf.New(3)},{b:leaf.New(4)}};a[0]=a[1];if a[0].b[0]==4{println("pass")}`, "1 2 -2 -1 3 4 -3 write -4"},
		{"inline refill", `a:=[2]node{{a:leaf.New(3)}};b:=a[0];a[0]=node{b:leaf.New(b.a[0]+1)};if a[0].b[0]==4{println("pass")}`, "1 2 -2 -1 3 4 -3 write -4"},
		{"inline rollback", `a:=[2]node{{a:leaf.New(3)}};b:=a[0];b=node{a:leaf.New(b.a[0]+1),b:fail()};_=b.b[0]`, "1 2 -2 -1 3 4 -4 5 -5 -3 write"},
		{"inline unwind", `a:=[2]node{{a:leaf.New(3)},{b:leaf.New(4)}};a[0]=a[1];if a[0].b[0]==4{panic(2)}`, "1 2 -2 -1 3 4 -3 -4 write"},
		{"root", `p=&node{a:leaf.New(p.b[0]+1)};if p.a[0]==3{println("pass")}`, "1 2 3 -2 -1 write -3"},
		{"child", `p.left=&node{a:leaf.New(4)};p.left=&node{b:leaf.New(p.left.a[0]+1)};if p.left.b[0]==5{println("pass")}`, "1 2 -2 -1 3 4 -3 write -4"},
		{"promote", `p.left=&node{a:leaf.New(3)};p=p.left;if p.a[0]==3{println("pass")}`, "1 2 3 -2 -1 write -3"},
		{"sibling", `p.left=&node{a:leaf.New(3)};p.right=&node{b:leaf.New(4)};p.left=p.right;if p.left.b[0]==4{println("pass")}`, "1 2 -2 -1 3 4 -3 write -4"},
		{"first", `p=&node{a:fail(),b:leaf.New(4)};_=p.b[0]`, "1 2 3 -3 -2 -1 write"},
		{"last", `p=&node{b:leaf.New(3),a:fail()};_=p.a[0]`, "1 2 3 -3 4 -4 -2 -1 write"},
		{"take leaf", `q:=p.a;p=new(node);if q[0]==1{println("pass")}`, "1 2 -2 write -1"},
		{"rehome", `p=&node{a:p.b};if p.a[0]==2{println("pass")}`, "1 2 -1 write -2"},
		{"partial move", `if !flag{q:=p.a;_=q[0]};p=new(node);println("pass")`, "1 2 -1 -2 write"},
		{"skipped move", `if flag{q:=p.a;_=q[0]};p=new(node);println("pass")`, "1 2 -2 -1 write"},
		{"detached", `q:=p.left;q.a=leaf.New(4);p=new(node);if q.a[0]==4{println("pass")}`, "1 2 3 -2 -1 write -3"},
		{"partial", `if flag{p.left.a=leaf.New(5)};p=new(node);println("pass")`, "1 2 -2 -1 write"},
		{"nested", `if !flag{q:=&node{b:leaf.New(3)};q=&node{b:leaf.New(4)};if q.b[0]==4{println("pass")}}`, "1 2 -2 -1 3 4 -3 write -4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type node struct{left,right *node; a,b *leaf.Page}
func fail()*leaf.Page{
	p:=leaf.New(9)
	if p[0]==9{panic(1)}
	return p
}
func replace(flag bool){
	p:=&node{a:leaf.New(1),b:leaf.New(2),left:new(node)}
	if p.a[0]!=1 {x:=fail();_=x[0]}
	`+tc.body+`
}
func main(){
	defer func(){if recover()!=nil{println("pass")}}()
	replace(false)
}`)
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}

// The destination p.left belongs to the old p. Moving that parent
// elsewhere keeps its new child live. Overwriting the last reference to
// the parent drops both it and its new child after the second store.
func TestRecordAssignmentTrace(t *testing.T) {
	for _, tc := range []struct{ name, assignment, events string }{
		{"discard", `p,p.left=q,r
 if p.data[0]==3 && p.left.data[0]==4 {println("pass")}`, "1 2 3 4 5 -5 -1 -2 write -4 -3"},
		{"retain", `old:=&node{data:leaf.New(6)}
 old,p,p.left=p,q,r
 if p.data[0]==3 && p.left.data[0]==4 && old.data[0]==1 && old.left.data[0]==5{println("pass")}`, "1 2 3 4 5 6 -6 -2 write -5 -4 -3 -1"},
		{"repeat", `p.left,p.left=q,r
 if p.left.data[0]==5 {println("pass")}`, "1 -1 2 3 4 5 -2 -4 -3 write -5"},
		{"overwritten cycle", `p.left,q.left,p.left=q,p,r
 println("pass")`, "1 2 3 4 5 -2 -4 -5 -3 -1 write"},
		{"split parent", `q,r=p,p.left
 if q.data[0]==1 && r.data[0]==2 {println("pass")}`, "1 2 3 4 5 -4 -3 -5 write -2 -1"},
		{"split and retire parent", `q,r=p,p.left
 _=q.data[0]
 q=new(node)
 if r.data[0]==2 {println("pass")}`, "1 2 3 4 5 -4 -3 -5 -1 write -2"},
		{"extract", `p,r=q,p.left
 if p.left.data[0]==4 && r.data[0]==2{println("pass")}`, "1 2 3 -3 4 5 -1 -5 write -4 -2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type node struct{ data *leaf.Page;left *node }
func main(){
 p:=&node{data:leaf.New(1),left:&node{data:leaf.New(2)}}
 q:=&node{data:leaf.New(3),left:&node{data:leaf.New(4)}}
 r:=&node{data:leaf.New(5)}
 _=r.data[0]
 `+tc.assignment+"}")
			checkProfiles(t, dir, "pass\n")
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}

// Abort one operand after acquiring its first leaf. All earlier operands
// and both original trees must still have exactly one live cleanup.
func TestRecordInitializerTrace(t *testing.T) {
	for _, tc := range []struct{ name, assignment, events string }{
		{"success", `p,q=&node{data:checked(3)},&node{left:&node{data:checked(4)}}
 if p.data[0]==3 && q.left.data[0]==4 {println("pass")}`, "1 2 3 4 -1 -2 write -4 -3"},
		{"repeated", `p,p=&node{data:checked(3)},&node{data:checked(4)}
 if p.data[0]==4 && q.data[0]==2 {println("pass")}`, "1 2 3 4 -1 -3 write -4 -2"},
		{"panic in first", `p,q=&node{data:checked(9)},&node{data:checked(4)}`, "1 2 3 -3 -2 -1 write"},
		{"panic in second", `p,q=&node{data:checked(3)},&node{data:checked(4),left:&node{data:checked(9)}}`, "1 2 3 4 5 -5 -4 -3 -2 -1 write"},
		// A record move reattaches the same leaf. If nothing can
		// read it after the assignment it can die before the call.
		{"unused move", `p,q=q,&node{data:checked(9)}`, "1 2 -2 3 -3 -1 write"},
		{"panic after move", `p,q=q,&node{data:checked(9)};println(p.data[0])`, "1 2 3 -3 -2 -1 write"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type node struct{data *leaf.Page;left *node}
func checked(n int)*leaf.Page{
 p:=leaf.New(n)
 if p[0]==9{panic(1)}
 return p
}
func work(){
 p:=&node{data:leaf.New(1)}
 q:=&node{data:leaf.New(2)}
 _=p.data[0];_=q.data[0]
 `+tc.assignment+`
}
func main(){defer func(){if recover()!=nil{println("pass")}}();work()}`)
			checkProfiles(t, dir, "pass\n")
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}

// A later store can displace a child acquired by an earlier operand.
// Both staged trees are still separate when the second operand fails.
func TestInlineTransferCleanup(t *testing.T) {
	for _, tc := range []struct{ name, body, events string }{
		{"short replace", `v,p:=node{data:checked(2)},&node{data:checked(3)}
 if v.data[0]==2 && p.data[0]==3{println("pass")}`, "1 2 3 -1 write -3 -2"},
		{"short extract", `old,v:=v,node{data:checked(2)}
 if v.data[0]==2 && old.data[0]==1{println("pass")}`, "1 2 write -2 -1"},
		{"short rollback", `v,p:=node{data:checked(2)},&node{data:checked(9)}
 _=p.data[0]`, "1 2 3 -3 -2 -1 write"},
		{"replace child", `v,v.left=node{data:checked(2),left:&node{data:checked(3)}},&node{data:checked(4)}
 if v.data[0]==2 && v.left.data[0]==4{println("pass")}`, "1 2 3 4 -1 -3 write -4 -2"},
		{"replace parent", `v.left,v=&node{data:checked(2)},node{data:checked(3),left:&node{data:checked(4)}}
 if v.data[0]==3 && v.left.data[0]==4{println("pass")}`, "1 2 3 4 -2 -1 write -4 -3"},
		{"partial initialization", `v,v.left=node{data:checked(2),left:&node{data:checked(9)}},&node{data:checked(4)}`, "1 2 3 -3 -2 -1 write"},
		{"last operand", `v,v.left=node{data:checked(2),left:&node{data:checked(3)}},&node{data:checked(9)}`, "1 2 3 4 -4 -3 -2 -1 write"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type node struct{data *leaf.Page;left *node}
func checked(n int)*leaf.Page{
 p:=leaf.New(n)
 if p[0]==9{panic(1)}
 return p
}
func work(){
 v:=node{data:leaf.New(1)}
 _=v.data[0]
 `+tc.body+`
}
func main(){defer func(){if recover()!=nil{println("pass")}}();work()}`)
			checkProfiles(t, dir, "pass\n")
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}

// Two paths may borrow the same allocation without adding a second
// cleanup obligation. Check the kernel trace as well as the values.
func TestPrivateGraphRelease(t *testing.T) {
	for _, tc := range []struct{ name, second, exit, events string }{
		{"return", "page(false)", "return", "1 2 -1 -2 write"},
		{"unwind", "page(false)", "panic(1)", "1 2 -1 -2 write"},
		{"partial", "page(true)", "return", "1 -1 write"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type node struct{ page *leaf.Page; next *node }
func pages(n *node)(*leaf.Page,*leaf.Page){return n.next.page,n.page}
func page(fail bool)*leaf.Page{ if fail {panic(1)};return leaf.New(7) }
func use(){
 a:=&node{page:leaf.New(3)}
 b:=&node{next:a,page:`+tc.second+`}
 a.next=b
 first,second:=pages(b)
 if first[0]+second[0]!=10||a.next.next.page[0]!=3{println("bad")}
 `+tc.exit+`
}
func main(){
 defer func(){if recover()!=nil{println("pass")}}()
 use()
 println("pass")
}`)
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}
