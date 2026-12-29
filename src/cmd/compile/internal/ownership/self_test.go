// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestRecordRing(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "container/ring"
func main(){
	var r ring.Ring
	p:=new(ring.Ring)
	for range 1024 {
		if r.Len()!=1 || p.Len()!=1 || (*ring.Ring).Len(&r)!=1 {return}
	}
	if (&ring.Ring{}).Len()==1 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

const selfLibrary = `package leaf
type Node struct { next, prev *Node; Value int }
func (r *Node) init() *Node {r.next=r;r.prev=r;return r}
func (r *Node) step() *Node {if r.next==nil{return r.init()};return r.next}
func (r *Node) each() *Node {return r.step()}
func (r *Node) Check() bool {
	if r==nil || r.each()!=r {return false}
	for n:=r.step();r!=n;n=n.next{r.Value++}
	r.Value++
	return r==r.step()
}
`

func TestRecordIdentity(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", selfLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	a:=leaf.Node{Value:40}
	b:=&leaf.Node{Value:41}
	if a.Check() && b.Check() && a.Check() && a.Value==42 && b.Value==42 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRecordIdentityReject(t *testing.T) {
	for _, tc := range []struct{ name, old, new string }{
		{"different", "return r.next", "return r.prev"},
		{"nil", "return r.next", "return nil"},
		{"cycle", "return r.init()", "return r.each()"},
		{"scalar", "r.prev=r", "r.Value++"},
		{"allocation", "return r.init()", "return new(Node)"},
		{"store", "r.prev=r", "r.next=new(Node)"},
		{"reassign", "r.prev=r", "r=nil"},
		{"init", "if r.next==nil", "if r.Value++;r.next==nil"},
		{"guard", "r.next==nil", "r.next!=nil"},
		{"fallthrough", "return r.init()", "if r.Value>0{return r.init()}"},
		{"other", "r.Value++}\n\tr.Value++", "r.Value++}\n\tif r.prev!=nil{return false};r.Value++"},
		{"effect", "return r.init()", "println(1);return r.init()"},
		{"delay", "r.prev=r", "defer println(1)"},
		{"body", "r!=n", "r==n"},
		{"exported", "prev", "Prev"},
		{"missing", "return r.init()", "return r.next"},
		{"receiver", "if r==nil", "r=nil;if r==nil"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			src := strings.ReplaceAll(selfLibrary, tc.old, tc.new)
			if src == selfLibrary {
				t.Fatal("unchanged input")
			}
			write(t, dir, "leaf/leaf.go", src)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){var r leaf.Node;_=r.Check()}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("checked: %v %s", err, out)
			}
		})
	}
}
