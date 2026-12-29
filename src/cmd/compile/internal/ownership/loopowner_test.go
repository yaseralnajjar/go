// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const loopCell = `
//go:noinline
func makeCell(i int) *int { p := new(int); *p = i; return p }
`

// Test the first entry, post, backedge and switch join independently.
// Both a moved and an occupied slot reach the conditional replacement.
func TestCarriedOwner(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
`+loopCell+`
func count(n int) int {
	p:=makeCell(7)
	for i:=0;i<n;i++ {
		switch i {
		case 0:
			q:=p
			p=makeCell(*q+1)
			continue
		case 1:
			r:=p
			p=makeCell(*r+1)
			break
		}
		if i%2==0 { q:=p; if *q<0{return -1} }
		p=makeCell(i)
	}
	return *p
}
func nested(n int)int{
	p:=makeCell(0)
	for i:=range n{
		for j:=range 4{
			q:=p
			if j==3 {break}
			p=makeCell(*q+1)
		}
		p=makeCell(i+1)
	}
	return *p
}
func total()int{
	p:=makeCell(1)
	q:=makeCell(2)
	for range 32{
		x,y:=p,q
		p,q=makeCell(*x+*y),makeCell(*x)
	}
	return *p
}
func shared()int{
	p:=makeCell(3)
	for i:=range 20{
		q:=p
		if *q!=3+i{return -1}
		*p++
	}
	return *p
}
func main(){
	if shared()==23 && count(0)==7 && count(1)==8 && count(2)==1 && count(1024)==1023 &&
		nested(256)==256 && total()==7881196{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestCarriedOwnerReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"continue", "for i:=range 3 {q:=p;if i==1{continue};p=makeCell(*q)}"},
		{"switch continue", "for i:=range 3{switch i{case 0:q:=p;c:=make(chan *int,1);c<-q;continue}}"},
		{"conditional break", "for range 3{q:=p;if *q==0{break};p=makeCell(*q)};_=*p"},
		{"break then restored elsewhere", "for i:=range 3{q:=p;if i==0{break};p=makeCell(i);_=*q};_=*p"},
		{"inner break", "for range 3{for range 2{q:=p;c:=make(chan *int,1);c<-q;break}}"},
		{"inner backedge", "for range 3{for range 2{q:=p;c:=make(chan *int,1);c<-q};p=makeCell(1)}"},
		{"post reads moved", "for i:=0;i<3;i+=*p{q:=p;c:=make(chan *int,1);c<-q}"},
		{"conditional move", "for i:=range 3{if i==0{q:=p;c:=make(chan *int,1);c<-q};_=*p;p=makeCell(i)}"},
		{"restore reads empty", "for range 2 {q:=p;p=makeCell(*p);_=*q}"},
		{"stale alias", "a:=p;for range 2{q:=p;p=makeCell(*q)};_=*a"},
		{"range destination", "q:=makeCell(2);for *p=range 3{p=makeCell(1);q=p};read(q)"},
		{"condition input", "q:=makeCell(2);for i:=0;i<3&&*p>0;i++{p=makeCell(1);q=p};read(q)"},
		{"bypass store", "q:=makeCell(2);for i:=range 3{if i>0{read(p);continue};p=makeCell(1);q=p};read(q)"},
		{"zero trip exit", "q:=makeCell(2);for i:=range 3{p=makeCell(i);q=p};read(p);read(q)"},
		{"labeled exit", "q:=makeCell(2);L:for{for i:=range 2{if i>0{break L};p=makeCell(1);q=p}};read(p);read(q)"},
		{"parallel input", "q:=makeCell(2);for range 3{p,q=makeCell(1),makeCell(*p);q=p};read(q)"},
		{"pending defer", "defer read(p);for range 2{q:=p;p=makeCell(*q)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+loopCell+"func read(p *int){_=*p}\nfunc main(){p:=makeCell(1);"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v\n%s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, ": ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected ownership rejection: %v\n%s", err, out)
			}
		})
	}
}
