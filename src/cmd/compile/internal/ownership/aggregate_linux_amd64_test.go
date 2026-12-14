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
		{"last", "3:leaf.New(1),0:leaf.New(2),fail()", "1 2 3 -3 -2 -1 write"},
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
