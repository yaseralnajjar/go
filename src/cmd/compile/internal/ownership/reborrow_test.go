// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

// Copying a pointer only to access its pointee need not transfer ownership.
// Exercise both branches of each join and the loop-carried use of p.
func TestReborrow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func New(n int)*int{p:=new(int);*p=n;return p}
func Add[T ~int](p *T,n T){ *p+=n }
func Change(p *int){q:=p; Add(q,1)}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type pair struct{x,y int}
func set(a,b *int){*a=3;*b=4}
func selectBorrow(c chan int){}
func sum(p *int)int{q:=p; return *p+*q}
func branch(b bool)*int{
	p:=leaf.New(1)
	if b {q:=p;*q=2}
	return p
}
func run(i int)int{
	p:=leaf.New(i)
	q:=p
	if i==1 {leaf.Change(q)} else {*p=2}
	for j:=range 3 {
		r:=p
		if j==1 {continue}
		*r+=j
	}
	switch i{
	case 1:
		r:=p
		*r++
		if i>0{break}
		return -1
	default:
		r:=p; *r++
	}
	return *p
}
func main(){
	p:=new(int);q:=p;*q=1;*p=2
	if *p!=2||sum(p)!=4{return}
	shared:=p
	if *p+*shared!=4{return}
	*p++
	x:=branch(true)
	y:=branch(false)
	if *x!=2 || *y!=1 || run(1)!=5 || run(0)!=5{return}
	v:=new(pair)
	w:=v;w.x=2;v.x++
	a:=&v.x; b:=&v.y
	set(a,b)
	if v.x!=3||v.y!=4{return}
	buf:=new([4]int)
	first:=&buf[0];last:=&buf[3]
	set(first,last)
	if buf[0]+buf[3]!=7{return}
	c:=make(chan int,1)
	go selectBorrow(c)
	select{case c<-0:r:=p;*r=4;default:return}
	if *p==4{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestReborrowConflicts(t *testing.T) {
	const prefix = `package main
type S struct{x,y int}
func cell()*int{return new(int)}
func use(p *int){*p++}
func read(p *int)int{return *p}
func returnAlias(p *int)*int{return p}
`
	for _, tc := range []struct{ name, code string }{
		{"owner after send", "p:=cell();q:=p;use(q);c:=make(chan *int,1);c<-q;use(p)"},
		{"nested assignment", "p:=cell();q:=p;*p,*q=1,2"},
		{"replacement", "p:=cell();q:=p;p=cell();use(q)"},
		{"shared write", "p:=cell();q:=p;*p=1;_=*q+*p"},
		{"shared update", "p:=cell();q:=p;*q+=*p;_=*p"},
		{"shared address", "p:=cell();q:=p;use(&*p);_=*q+*p"},
		{"branch", "p:=cell();q:=p;if *p==0{use(q)};use(p)"},
		{"backedge", "p:=cell();q:=p;for i:=range 2{*q=i;p=cell()};use(p)"},
		{"continue", "p:=cell();q:=p;for i:=range 2{*q=i;p=cell();continue};use(p)"},
		{"for post", "p:=cell();q:=p;for i:=0;i<2;use(p){*q=i;i++};use(p)"},
		{"field", "p:=new(S);q:=&p.x;p.x++;use(q)"},
		{"whole owner", "p:=new(S);q:=&p.x;r:=p;use(q);r.x++"},
		{"aliasing fields", "p:=new(S);q:=&p.x;r:=&p.x;use(q);use(r)"},
		{"array", "p:=new([4]int);q:=&p[1];p[1]++;use(q)"},
		{"dynamic index", "p:=new([4]int);q:=&p[1];i:=1;p[i]++;use(q)"},
		{"deferred pointer", "p:=cell();q:=p;defer use(q);p=cell()"},
		{"escaping alias", "p:=cell();q:=p;r:=returnAlias(q);p=cell();use(r)"},
		{"closure", "p:=cell();q:=p;f:=func()int{return *q};p=cell();_=f()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", prefix+"func main(){"+tc.code+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v\n%s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected ownership rejection: %v\n%s", err, out)
			}
		})
	}
}

// Scalar operands read from either side of a shared borrow are copies.
// Passing one through a map operation, method or interface retains no
// pointer to the owner.
func TestSharedReadOperands(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type N int
func(n N) M()int{return int(n)}
func(n N) Add(x int)int{return int(n)+x}
type I interface{M()int}
func main(){
	p:=new(N)
	*p=2
	q:=p
	var x I=*p
	if x.M()!=2 || (*p).M()!=2 || N(1).Add(int(*p))!=3{return}
	if int(*q)!=2{return}
	a:=new(int)
	*a=3
	b:=a
	m:=make(map[bool]int)
	m[true]=*a
	m[true]+=*a
	if m[true]!=6||*b!=3{return}
	key:=new(bool)
	*key=true
	saved:=key
	delete(m,*key)
	if len(m)==0&&*saved{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

// Keep a projected borrow live across calls, joins and loop backedges.
// A call may access an unrelated field of the same receiver.
func TestNestedReborrow(t *testing.T) {
	dir := setup(t)
	const types = `
type Pair struct { Left, Right int }
type Record struct { Head int; Rows [3]Pair; Tail int }
func (p *Record) Bump(){p.Head++;p.Tail++}
func (p *Record) Touch(){p.Rows[1].Right++}
func (p *Record) Other(q *Record){p.Tail++;q.Rows[1].Right++}
`
	write(t, dir, "leaf/leaf.go", "package leaf\n"+types+counterLibrary[len("package leaf\n"):])
	const prefix = `package main
import "example.org/check/leaf"
` + types + `
func use(a,b *int){*a+=1;*b+=2}
func main(){
	p:=new(Record)
	q:=new(leaf.Record)
	r:=new(leaf.Counter)
	a:=&p.Rows[1].Right
	b:=&(*q).Rows[1].Right
	c:=&r.Pos.A[1]
`
	const body = `
	for i:=range 3 {
		if i==1 { p.Rows[1].Left++ }else{p.Rows[0].Right++}
		q.Rows[2].Right++
		p.Bump()
		q.Bump()
		r.Add(1)
		use(a,b)
		*c++
	}
	if *a==3 && *b==6 && *c==3 && p.Head==3 && q.Tail==3 && r.N==3 {println("ok")}
}`
	write(t, dir, "main.go", prefix+body)
	checkProfiles(t, dir, "ok\n")
	for _, op := range []string{"p.Touch()", "q.Touch()", "p.Other(p)", "q.Other(q)", "p.Rows[1].Right++", "(*q).Rows[1].Right++", "i:=1;p.Rows[i].Right++", "q.Rows[1].Right=*b", "r.Pos.A[1]++", "p=new(Record)"} {
		write(t, dir, "main.go", prefix+op+"\n"+body)
		if out, err := build(t, dir); err != nil {
			t.Fatalf("%s ordinary: %v %s", op, err, out)
		}
		if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
			t.Fatalf("%s: %v %s", op, err, out)
		}
	}
}
