// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const chainOwner = `package main
type link[T any] struct {next *link[T]; item *T}
func cell(n int)*int{p:=new(int);*p=n;return p}
func bump(p *int){*p++}
`

func TestChainOwner(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"saved", `old:=h;h=h.next;h=nil;bump(old.item);if *old.item==3{println("pass")}`},
		{"saved next", `old:=h;h=old.next;h=&link[int]{h,cell(5)};if *old.item==2&&h!=nil&&*h.item==5{println("pass")}`},
		{"relink", `var b *link[int];for h!=nil{old:=h;h=old.next;b=&link[int]{b,old.item}};if b!=nil&&*b.item==1{println("pass")}`},
		{"take", `p:=h.item;h=h.next;bump(p);if *p==3&&h!=nil&&*h.item==1{println("pass")}`},
		{"replace", `h.item=cell(4);bump(h.item);if *h.item==5{println("pass")}`},
		{"reset", `h=nil;h=&link[int]{h,cell(9)};if h!=nil&&*h.item==9{println("pass")}`},
		{"transfer", `p:=h.item;h=h.next;ch:=make(chan *int,1);ch<-p;q:=<-ch;if *q==2{println("pass")}`},
		{"traverse", `for p:=h;p!=nil;p=p.next{bump(p.item)};sum:=0;for p:=h;p!=nil;p=p.next{sum=10*sum+*p.item};if sum==32{println("pass")}`},
		{"reverse", `var b *link[int];for h!=nil{p:=h.item;h=h.next;b=&link[int]{b,p}};if b!=nil&&*b.item==1{println("pass")}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", chainOwner+`func main(){var h *link[int];h=&link[int]{h,cell(1)};h=&link[int]{h,cell(2)};`+tc.body+"}")
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestChainRecordValue(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type point struct{x,y int}
type node struct{p point;next *node}
func main(){
	var h *node
	for i:=range 32768{h=&node{point{i,-i},h}}
	for p:=h;p!=nil;p=p.next{p.p.x++}
	for h!=nil{if h.p.x+h.p.y!=1{return};h=h.next}
	println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestChainOwnerReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"saved link", `old:=h;h=old.next;h=old.next`},
		{"rewrite link", `old:=h;h=h.next;old.next=h`},
		{"capture", `old:=h;h=h.next;defer func(){bump(old.item)}()`},
		{"intervening", `old:=h;bump(h.item);h=h.next;bump(old.item)`},
		{"saved alias", `q:=h.item;old:=h;h=h.next;bump(old.item);bump(q)`},
		{"saved slot", `old:=h;h=h.next;q:=&old.item;*q=cell(3)`},
		{"saved double", `old:=h;h=h.next;h=&link[int]{h,old.item};bump(old.item)`},
		{"nil", `h=&link[int]{next:h}`},
		{"dup", `h=&link[int]{h,h.item}`},
		{"stack", `x:=1;h=&link[int]{h,&x}`},
		{"moved", `p:=cell(4);h=&link[int]{h,p};bump(p)`},
		{"borrow", `p:=h.item;h=nil;bump(p)`},
		{"replace", `p:=h.item;h.item=cell(3);bump(p)`},
		{"alias", `p:=h.item;q:=h.item;h=h.next;bump(p);bump(q)`},
		{"second pop", `p:=h.item;h=h.next;h=h.next;bump(p)`},
		{"cursor", `for p:=h;p!=nil;p=p.next{h=nil;bump(p.item)}`},
		{"escape", `for p:=h;p!=nil;p=p.next{defer bump(p.item)}`},
		{"slot", `q:=&h.item;*q=cell(3)`},
		{"dangling", `p:=h.item;h=h.next;h=&link[int]{h,p};bump(p)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", chainOwner+`func main(){var h *link[int];h=&link[int]{h,cell(1)};`+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

const genericChainLibrary = `package leaf
type scalar interface{ ~int|~int8|~uint16|~uint64|~float64 }
type node[T scalar] struct{item *T;next *node[T]}
type link[T scalar] struct{item T;next *link[T]}
func cell[T scalar](x T)*T{return new(x)}
func Run[T scalar](x T,n int) T {
	var h *node[T]
	for i:=range n{
		p:=cell(x+T(i))
		h=&node[T]{p,h}
	}
	for p:=h;p!=nil;p=p.next{*p.item++}
	var a []*T
	for h!=nil{
		old:=h
		h=old.next
		a=append(a,old.item)
	}
	var b *link[T]
	for len(a)>0{
		p:=a[len(a)-1]
		a=a[:len(a)-1]
		b=&link[T]{*p,b}
	}
	var sum T
	for b!=nil{sum+=b.item;b=b.next}
	return sum
}
`

func TestGenericChain(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", genericChainLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type Score int
func main(){
	if leaf.Run(Score(3),3)!=15||leaf.Run(int8(-3),4)!=-2||leaf.Run(uint64(0),0)!=0{return}
	if leaf.Run(uint16(0),256)!=32896||leaf.Run(uint64(0),257)!=33153{return}
	if leaf.Run(0.5,4)==12{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestGenericChainReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"stale", `p:=h.item;old:=h;h=old.next;return *old.item+*p`},
		{"after transfer", `p:=h.item;h=h.next;var s []*T;s=append(s,p);return *p`},
		{"duplicate", `var s []*T;s=append(s,h.item);return *h.item`},
		{"detached link", `old:=h;h=old.next;return *old.next.item`},
		{"cycle", `h.next=h;return *h.item`},
		{"borrow input", `h=&node[T]{&x,h};return *h.item`},
		{"pointer shape", `return pointerShape(cell(x))`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", genericChainLibrary+`
func pointerShape[T scalar,P ~*T](p P)T{
	var s []P
	s=append(s,p)
	return *s[0]
}
func Bad[T scalar](x T)T{
	var h *node[T]
	h=&node[T]{cell(x),h}
	`+tc.body+"}")
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){_=leaf.Bad(42)}`)
			rejectProfiles(t, dir)
		})
	}
}
