// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const listPackage = `package list
type Link[T any] struct{Value T;Next *Link[T]}
func Prepend[T any](h *Link[T],v T)*Link[T]{return &Link[T]{v,h}}
type Node struct{Value int;Next *Node}
func Push(h *Node,v int)*Node{return &Node{v,h}}
type Entry struct{Value *int;Next *Entry}
func Own(v int,h *Entry)*Entry{return &Entry{Next:h,Value:new(v)}}
type Pair struct{A int;Next *Pair;B int}
func Add(b int,h *Pair,a int)*Pair{return &Pair{a,h,b}}
`

func TestChainFactory(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"local", `package main
type node struct{v int;next *node}
func push(h *node,v int)*node{return &node{v,h}}
func main(){
    var h *node
    for i:=range 7{h=push(h,i+3)}
    sum:=0
    for h!=nil{p:=h;sum+=p.v;h=h.next}
    if sum==42{println("ok")}
}`},
		{"import", `package main
import "example.org/check/list"
func main(){
    h:=list.Push(nil,3)
    for i:=range 6{h=list.Push(h,i+4)}
    sum:=0
    for p:=h;p!=nil;p=p.Next{q:=p;sum+=q.Value}
    if sum==42{println("ok")}
}`},
		{"owner", `package main
import "example.org/check/list"
func main(){
    var h *list.Entry
    for i:=range 7{h=list.Own(i+3,h)}
    sum:=0
    for h!=nil{p:=h;sum+=*p.Value;h=h.Next}
    if sum==42{println("ok")}
}`},
		{"order", `package main
import "example.org/check/list"
func next(p *int)int{*p++;return *p}
func main(){
    var h *list.Pair
    x:=0
    for range 3{h=list.Add(next(&x),h,next(&x))}
    for h!=nil{if h.A!=x || h.B!=x-1{return};x-=2;h=h.Next}
    if x==0{println("ok")}
}`},
		{"middle", `package main
import "example.org/check/middle"
func main(){if middle.Sum(7)==42{println("ok")}}`},
		{"generic local", `package main
type Node[T any] struct{v T; next *Node[T]}
func push[T ~int](h *Node[T],v T)*Node[T]{return &Node[T]{v,h}}
func run[T ~int](n T) T{
 var h *Node[T]
 h=push(h,n)
 if h!=nil{return h.v};return 0
}
func main(){
 var h *Node[int]
 h=push(h,42)
 if h!=nil && run(h.v)==42{println("ok")}
}`},
		{"generic import", `package main
import "example.org/check/list"
type Count uint16
func main(){
    var a *list.Link[Count]
    var b *list.Link[uint16]
    for i:=range 7{
        a=list.Prepend(a,Count(i))
        b=list.Prepend(b,uint16(6-i))
    }
    var total uint16
    for a!=nil{total+=uint16(a.Value);a=a.Next}
    for b!=nil{total+=b.Value;b=b.Next}
    if total==42{println("ok")}
}`},
		{"generic relay", `package main
import "example.org/check/list"
func sum[T ~uint32](v T) T{
    var h *list.Link[T]
    for range 7{h=list.Prepend(h,v)}
    var total T
    for p:=h;p!=nil;p=p.Next{q:=p;total+=q.Value}
    return total
}
func main(){if sum(uint32(6))==42{println("ok")}}
`},
		{"replace", `package main
import "example.org/check/list"
func main(){
    var h *list.Node
    h=list.Push(h,10)
    if h!=nil{h=list.Push(nil,h.Value+32)}
    if h!=nil && h.Value==42{println("ok")}
}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "list/list.go", listPackage)
			write(t, dir, "middle/middle.go", `package middle
import "example.org/check/list"
func Sum(n int)int{
    var h *list.Node
    for i:=range n{h=list.Push(h,i+3)}
    sum:=0
    for h!=nil{sum+=h.Value;h=h.Next}
    return sum
}`)
			write(t, dir, "main.go", tc.body)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestChainFactoryReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"alias", `h=list.Push(h,1);p:=h;h=list.Push(h,2);if p!=nil{println(p.Value)}`},
		{"shared tail", `h=list.Push(h,1);q:=list.Push(h,2);if h!=nil && q!=nil{println(h.Value)}`},
		{"function", `push:=list.Push;fp:=&push;h=(*fp)(h,1);if h!=nil{println(h.Value)}`},
		{"escape", `h=list.Push(h,1);defer func(){if h!=nil{println(h.Value)}}()`},
		{"unguarded", `if h!=nil{h=list.Push(h,2)};println(h.Value)`},
		{"effectful head", `h=list.Push(h,1);h=list.Push(h,replace(&h));if h!=nil{println(h.Value)}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "list/list.go", listPackage)
			helper := ""
			if tc.name == "effectful head" {
				helper = "func replace(p **list.Node)int{*p=nil;return 1}"
			}
			write(t, dir, "main.go", `package main
import "example.org/check/list"
`+helper+`
func main(){var h *list.Node;`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}
