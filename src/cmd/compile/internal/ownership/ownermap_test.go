// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestOwnerMap(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type K uint64
type Table map[K]*int
func cell(x int)*int{p:=new(int);*p=x;return p}
func inc(p *int){*p++}
func main(){
	const last K=^K(0)
	m:=make(Table)
	p:=cell(1)
	m[last]=p
	m[0]=cell(len(m))
	inc(m[last])
	if len(m)!=2 || *m[last]!=2 || *m[0]!=1{return}
	m[last]=cell(*m[last]+len(m))
	delete(m,0)
	delete(m,0)
	if len(m)!=1 || *m[last]!=4{return}
	m[0]=cell(7)
	clear(m)
	if len(m)!=0{return}
	m[last]=new(int)
	*m[last]=3
	b:=make(map[bool]*int)
	b[true]=new(int)
	b[false]=cell(7)
	*b[true]=*m[last]+*b[false]
	if len(b)==2 && *b[true]==10 {println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestOwnerMapReject(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"move", "p:=cell();m[0]=p;_=*p"},
		{"copy after delete", "m[0]=cell();p:=m[0];delete(m,0);_=*p"},
		{"duplicate", "p:=cell();m[0]=p;m[1]=p"},
		{"missing", "_=*m[0]"},
		{"removed", "m[1]=cell();delete(m,1);_=*m[1]"},
		{"clear", "m[1]=cell();clear(m);_=*m[1]"},
		{"defer after delete", "m[1]=cell();defer read(m[1]);delete(m,1);defer read(m[1])"},
		{"captured", "m[1]=cell();f:=func(){read(m[1])};f()"},
		{"conditional delete", "m[0]=cell();if len(m)>0{delete(m,0)}"},
		{"dynamic lookup", "m[1]=cell();n:=1;_=*m[n]"},
		{"dynamic deleted load", "m[1]=cell();n:=1;delete(m,n);_=*m[n]"},
		{"comma ok", "m[1]=cell();_,ok:=m[1];_=ok"},
		{"transfer", "m[1]=cell();c:=make(chan *int,1);c<-m[1]"},
		{"alias", "m[1]=cell();a:=m;read(a[1])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func cell()*int{return new(int)}
func read(*int){}
func main(){m:=make(map[int]*int);`+tc.code+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want ownership rejection: %v %s", err, out)
			}
		})
	}
}

func TestEntrySelection(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"direct", `q:=m[0];*q++;println(*q)`},
		{"replace", `q:=m[0];add(q,3);m[0]=cell(7);println(*m[0])`},
		{"delete", `q:=m[0];*q++;delete(m,0);println(*m[1],len(m))`},
		{"reinsert", `q:=m[0];*q++;delete(m,0);m[0]=cell(9);q=m[0];println(*q)`},
		{"clear", `var q *int;if flag{q=m[0]}else{q=m[1]};add(q,2);println(*m[0],*m[1]);clear(m)`},
		{"loop", `for i:=range 8{p:=m[1];if i%3==0{p=m[0]};*p++};println(*m[0],*m[1])`},
		{"local", `a:=cell(3);p:=m[0];if flag{p=a};add(p,2);println(*m[0],*a)`},
		{"disjoint", `q:=m[0];delete(m,1);add(q,3);println(*m[0])`},
		{"moved in", `p:=cell(4);m[2]=p;q:=m[2];*q++;println(*m[2])`},
		{"second map", `n:=make(map[int]*int);n[0]=cell(7);q:=m[0];if flag{q=n[0]};add(q,2);println(*m[0],*n[0])`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", loanHelpers+`func run(flag bool){
				m:=make(map[int]*int)
				m[0]=cell(1)
				m[1]=cell(2)
				`+tc.body+`
			}
			func main(){run(true);run(false)}`)
			for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
				compareAppendOutput(t, dir, flags...)
			}
		})
	}
}

func TestEntrySelectionReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"replace", `q:=m[0];m[0]=cell(3);*q++`},
		{"clear", `q:=m[0];clear(m);*q++`},
		{"reinsert", `q:=m[0];delete(m,0);m[0]=cell(3);*q++`},
		{"maybe removed", `q:=m[0];if flag{q=m[1]};delete(m,1);*q++`},
		{"partly rebound", `q:=m[0];clear(m);if flag{moved:=cell(3);q=moved};*q++`},
		{"store", `q:=m[0];m[2]=q`},
		{"conflict", `q:=m[0];*m[0]++;*q++`},
		{"shared write", `q:=m[0];println(*m[0]);add(q,1)`},
		{"escape", `q:=m[1];c:=make(chan *int,1);c<-q`},
		{"defer", `q:=m[1];defer add(q,1);clear(m)`},
		{"two names", `q:=m[0];p:=m[0];*p++;*q++`},
		{"capture", `q:=m[0];f:=func(){*q++};delete(m,0);f()`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", loanHelpers+`func run(flag bool){
				m:=make(map[int]*int)
				m[0]=cell(1);m[1]=cell(2)
				`+tc.body+`
			}
			func main(){run(false)}`)
			rejectProfiles(t, dir)
		})
	}
}

// Check the imported write summary when the selected pointer and an
// entry alias each other at a call. A shared read remains legal.
func TestEntrySelectionEffects(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Read(p,q *int)int{return *p+*q}
func Write(p,q *int)int{*q++;return *p+*q}
func Update(p,q *int)int{*p++;return *p+*q}
`)
	const header = `package main
import "example.org/check/leaf"
func run(flag bool)int{
	m:=make(map[int]*int)
	m[0]=new(int);m[1]=new(int);m[2]=new(int)
	p:=m[0];if flag{p=m[1]}
	return `
	const tail = `
}
func main(){if run(true)==1&&run(false)==1{println("pass")}}`
	write(t, dir, "main.go", header+`leaf.Read(p,m[0])+leaf.Write(p,m[2])`+tail)
	checkProfiles(t, dir, "pass\n")
	for _, expr := range []string{"leaf.Write(p,m[1])", "leaf.Update(p,m[0])", "leaf.Write(m[0],p)", "leaf.Update(m[1],p)"} {
		write(t, dir, "main.go", header+expr+tail)
		rejectProfiles(t, dir)
	}
}
