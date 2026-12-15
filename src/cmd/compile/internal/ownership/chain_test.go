// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"strings"
	"testing"
)

func TestChain(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Node struct{value int;next *Node}
func stack(n int)bool{
	var head *Node
	for i:=range n{head=&Node{value:i,next:head}}
	for head!=nil{
		n--
		if head.value!=n{return false}
		head=head.next
	}
	return n==0
}
func main(){if stack(0)&&stack(1)&&stack(100000){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestChainUpdates(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Link struct{ next *Link; tag bool }
type Entry[T any] struct{ value T; next *Entry[T] }
func change(n int)bool{
	var a *Link
	var b *Entry[int]
	for i:=range n {
		a=&Link{next:a,tag:i%2==0}
		b=&Entry[int]{i,b}
	}
	for b!=nil{
		b.value++
		if a!=nil{
			if a.tag!=(b.value%2==1){return false}
			a=a.next
		}else{return false}
		b=b.next
	}
	a=&Link{next:a}
	if a!=nil {if a.tag{return false}}else{return false}
	a=nil
	b=&Entry[int]{next:b,value:1}
	if b!=nil {b=&Entry[int]{next:b,value:b.value+2}}
	if b!=nil {return a==nil && b.value==3}
	return false
}
func main(){if change(1024)&&change(0){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestChainReject(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"empty", "_=h.value"},
		{"unguarded pop", "h=h.next"},
		{"cycle", "if h!=nil{h.next=h}"},
		{"retain", "p:=h;h=h.next;_=p"},
		{"interior", "if h!=nil{use(&h.value)}"},
		{"escape", "defer func(){_=h}()"},
		{"different root", "var b *Node;h=&Node{next:b};_=h"},
		{"second pop", "for h!=nil{h=h.next;h=h.next}"},
		{"nested selector", "if h!=nil{_=h.next.value}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\ntype Node struct{value int;next *Node}\nfunc use(*int){}\nfunc run(n int){var h *Node;for i:=range n{h=&Node{i,h}};"+tc.code+"}\nfunc main(){run(0)}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected rejection: %v %s", err, out)
			}
		})
	}
}

// Compute the reference with a slice in the test process. The program
// under test uses a recursive type and reports a digest of every top.
func TestChainHistory(t *testing.T) {
	const steps = 1 << 18
	var values []uint64
	x, hash := uint64(1), uint64(0)
	for range steps {
		x = x*6364136223846793005 + 1
		switch {
		case x>>56 == 0:
			values = values[:0]
		case x>>63 == 1:
			values = append(values, x)
		case len(values) > 0:
			values = values[:len(values)-1]
		}
		hash *= 16777619
		if n := len(values); n != 0 {
			hash ^= values[n-1]
		}
	}
	dir := setup(t)
	write(t, dir, "main.go", fmt.Sprintf(`package main
type Node struct{value uint64;next *Node}
func main(){
	var h *Node
	x,hash:=uint64(1),uint64(0)
	for range %d{
		x=x*6364136223846793005+1
		if x>>56==0{h=nil}else if x>>63==1{h=&Node{x,h}}else if h!=nil{h=h.next}
		hash*=16777619
		if h!=nil{hash^=h.value}
	}
	if hash==%d{println("ok")}
}`, steps, hash))
	checkProfiles(t, dir, "ok\n")
}

func TestChainFields(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Node[T any]struct{ code byte; next *Node[T]; value T; odd bool }
func run(n int) bool{
	var h *Node[int64]
	for i:=range n{h=&Node[int64]{odd:i%2==1,value:int64(i),next:h,code:byte(i)}}
	for h!=nil{
		n--
		if h.code!=byte(n)||h.value!=int64(n)||h.odd!=(n%2==1){return false}
		h.code++
		h.value+=3
		h.odd=!h.odd
		if h.code!=byte(n+1)||h.value!=int64(n+3)||h.odd!=(n%2==0){return false}
		h=h.next
	}
	return n==0
}
func main(){if run(0)&&run(1)&&run(1025)&&run(65537){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestChainPushOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type item struct{x,y,z byte;next *item}
var seq int
func value(v byte)byte{seq=seq*10+int(v);return v}
func main(){
	var h *item
	h=&item{z:value(3),next:h,x:value(1),y:value(2)}
	if h!=nil {h=&item{y:h.z,x:h.y,z:h.x,next:h}}else{return}
	if h!=nil{if h.x!=2||h.y!=3||h.z!=1{return};h=h.next}else{return}
	if h!=nil{if h.x!=1||h.y!=2||h.z!=3{return}}else{return}
	h=nil
	h=&item{next:h}
	if h!=nil&&h.x==0&&h.y==0&&h.z==0&&seq==312{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestChainFieldReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"unguarded", "_=h.x"},
		{"stale link", "if h!=nil{old:=h;h=h.next;_=old.next}"},
		{"retained", "if h!=nil{p:=&h.x;h=h.next;_=*p}"},
		{"cycle", "if h!=nil{h.next=h}"},
		{"skip", "if h!=nil{h=h.next.next}"},
		{"alias", "var q *pair;q=h;_=q"},
		{"different head", "var q *pair;h=&pair{next:q,x:1}"},
		{"post pop", "if h!=nil{h=h.next;_=h.y}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type pair struct{x int;next *pair;y bool}
func run(n int){
	var h *pair
	for i:=range n{h=&pair{i,h,true}}
	`+tc.body+`
}
func main(){run(0)}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership", "-gcflags=all=-N -l"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected rejection: %v %s", err, out)
			}
		})
	}
}

func TestChainTraversal(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type node struct{x int;next *node; mark bool}
func scan(n int)bool{
	var h *node
	for i:=range n{h=&node{x:i,next:h}}
	left:=n
	for p:=h;p!=nil;p=p.next{
		left--
		if p.x!=left{return false}
		if p.x%2==0{continue}
		p.mark=true
		p.x++
	}
	if left!=0{return false}
	for p:=h;p!=nil;p=p.next{
		if p.x%2!=0{return false}
		if p.mark {break}
	}
	h=&node{next:h,x:99}
	if h!=nil {if h.x!=99{return false};h=h.next}
	for h!=nil{
		n--
		if h.mark!=(n%2!=0)||h.x!=n+n%2{return false}
		h=h.next
	}
	return n==0
}
func main(){if scan(0)&&scan(1)&&scan(3)&&scan(65536){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestWorkerChainTraversal(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type node struct{n int; next *node}
func work(c chan int,n int){
	var h *node
	for i:=range n{h=&node{i,h}}
	sum:=0
	for p:=h;p!=nil;p=p.next{sum+=p.n}
	for p:=h;p!=nil;p=p.next{sum-=p.n}
	if h!=nil{sum+=h.n}
	c<-sum
}
func main(){c:=make(chan int);go work(c,500);go work(c,400);a:= <-c;b:= <-c;if a+b==898{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestChainTraversalReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"copy cursor", "q:=p;_=q.x"},
		{"change cursor", "p=p.next"},
		{"change link", "p.next=nil"},
		{"cycle", "p.next=p"},
		{"read link", "_=p.next.x"},
		{"retain field", "q:=&p.x;*q=7"},
		{"capture", "func(){p.x++}()"},
		{"defer", "defer func(){_=p.x}()"},
		{"replace head", "h=&node{next:h}"},
		{"pop head", "h=h.next"},
		{"clear", "h=nil"},
		{"nested", "for q:=p;q!=nil;q=q.next{_=q.x}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type node struct{x int;y int;next *node}
func run(n int){
	var h *node
	for i:=range n{h=&node{i,i,h}}
	for p:=h;p!=nil;p=p.next{`+tc.body+`}
}
func main(){run(3)}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected rejection: %v %s", err, out)
			}
		})
	}
}

func TestChainDetach(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type node struct{x,y int; next *node}
func main(){
	var h *node
	for i:=range 65536{h=&node{i,-i,h}}
	left:=65536
	for h!=nil{
		old:=h
		h=h.next
		left--
		if old.x!=left||old.y!=-left{return}
		old.x++
		h=&node{old.x,old.y,h}
		if h!=nil{if h.x!=left+1{return};h=h.next}else{return}
	}
	if left==0{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}
