// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

// A boxed value has its own copy, even if an argument writes the
// concrete source or a method modifies the value receiver.
func TestInterfaceRecord(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
type Point struct{X,Y int}
func (p Point) Sum(k int)int{p.X+=k;return p.X+p.Y}
func Add(p Point,k int)int{p.Y+=k;return p.X+p.Y}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type Sum interface{Sum(k int)int}
type line [2]int
func(v line)Sum(k int)int{return v[0]*v[1]+k}
func run()bool{
	p:=leaf.Point{X:2,Y:7}
	var s Sum=p
	p.X=101
	if s.Sum(1)!=10||s.Sum(2)!=11||leaf.Add(p,3)!=111||p.Y!=7{return false}
	for i:=range 1024{
		if i%2==0{
			s=line{i,2}
		}else{
			s=leaf.Point{X:1,Y:i}
		}
		n:=s.Sum(5)
		if i%2==0&&n!=2*i+5||i%2==1&&n!=i+6{return false}
	}
	return true
}
func main(){if run(){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestInterfacePointer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type counter struct{v int}
type Adder interface{Add(k int)int}
func(c *counter)Add(k int)int{c.v+=k;return c.v}
func borrow(p *counter)int{var s Adder=p;return s.Add(9)}
func run()bool{
	p:=new(counter)
	p.v=1
	if borrow(p)!=10{return false}
	var s Adder=p
	return s.Add(10)==20&&s.Add(22)==42
}
func main(){if run(){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestInterfacePointerReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"use after send", "c:=make(chan *counter,1);var s Adder=p;c<-p;_=s.Add(1)"},
		{"already sent", "c:=make(chan *counter,1);c<-p;var s Adder=p;_=s.Add(1)"},
		{"conflicting write", "var s Adder=p;p.v=5;_=s.Add(1)"},
		{"second binding", "var s Adder=p;q:=new(counter);s=q;_=s.Add(1)"},
		{"change type", "var s Adder=constant(0);s=p;_=s.Add(1)"},
		{"pointer to value", "var s Adder=p;s=constant(0);_=s.Add(1)"},
		{"deferred", "var s Adder=p;defer s.Add(1)"},
		{"method value", "var s Adder=p;f:=s.Add;_=f(1)"},
		{"retained", "var s Adder=p;func(){_=s.Add(1)}()"},
		{"nil", "var q *counter;var s Adder=q;_=s.Add(1)"},
		{"pointer field", "var s Adder=box{Ptr:p};_=s.Add(1)"},
		{"string field", "var s Adder=text{s:\"value\"};_=s.Add(1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type Adder interface{Add(int)int}
type counter struct{v int}
func(c *counter)Add(k int)int{c.v+=k;return c.v}
type constant int
func(c constant)Add(k int)int{return int(c)+k}
type box struct{constant;Ptr *counter}
type text struct{constant;s string}
func main(){p:=new(counter);p.v=3;`+tc.body+`}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected rejection: %v %s", err, out)
			}
		})
	}
}
