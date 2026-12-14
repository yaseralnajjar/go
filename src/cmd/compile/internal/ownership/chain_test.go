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
