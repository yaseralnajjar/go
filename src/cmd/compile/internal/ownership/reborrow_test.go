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
		{"replacement", "p:=cell();q:=p;use(p);p=cell();use(q)"},
		{"shared write", "p:=cell();q:=p;*p=1;_=*q+*p"},
		{"shared update", "p:=cell();q:=p;*q+=*p;_=*p"},
		{"shared address", "p:=cell();q:=p;use(&*p);_=*q+*p"},
		{"branch", "p:=cell();q:=p;if *p==0{use(q)};use(p)"},
		{"backedge", "p:=cell();q:=p;for i:=range 2{*q=i;p=cell()};use(p)"},
		{"continue", "p:=cell();q:=p;for i:=range 2{*q=i;p=cell();continue};use(p)"},
		{"for post", "p:=cell();q:=p;for i:=0;i<2;use(p){*q=i;i++};use(p)"},
		{"same slice element", "s:=make([]int,2);p:=&s[0];q:=&s[0];use(p);use(q)"},
		{"write during loan", "s:=make([]int,2);p:=&s[0];s[0]++;use(p)"},
		{"variable index", "s:=make([]int,2);for i:=range s{p:=&s[i];s[0]++;use(p)}"},
		{"slice replacement", "var s []int;s=append(s,1);p:=&s[0];s=append(s,s...);use(p)"},
		{"slice backedge", "s:=make([]int,2);p:=&s[0];for range 2{use(p);s=append(s,2)}"},
		{"slice one edge", "s:=make([]int,2);p:=&s[0];if len(s)>0{s=append(s,2)};use(p)"},
		{"defer element", "s:=make([]int,2);p:=&s[0];defer use(p);s=append(s,2)"},
		{"element captured", "s:=make([]int,2);p:=&s[0];f:=func(){use(p)};s=append(s,2);f()"},
		{"element carried by channel", "s:=make([]int,2);p:=&s[0];c:=make(chan *int,1);c<-p"},
		{"field", "p:=new(S);q:=&p.x;p.x++;use(q)"},
		{"whole owner", "p:=new(S);q:=&p.x;r:=p;use(q);r.x++"},
		{"aliasing fields", "p:=new(S);q:=&p.x;r:=&p.x;use(q);use(r)"},
		{"snapshot after dynamic growth", "var b []byte;b=append(b,1);for range 2{if len(b)>0{v:=b[:];b=append(b,7);s:=string(v);println(s)}}"},
		{"snapshot after dynamic make", "n:=cell();*n=3;size:=*n;if size>=0&&size<4{b:=make([]byte,size);v:=b[:];b=append(b,7);s:=string(v);println(s)}"},
		{"snapshot in loop", "var b []byte;b=append(b,1);for range 2{v:=b[:];for range 3{s:=string(v);println(s);b=append(b,7)}}"},
		{"snapshot unchecked endpoint", "var a [4]byte;i:=cell();*i=4;s:=string(a[:*i]);println(s)"},
		{"array", "p:=new([4]int);q:=&p[1];p[1]++;use(q)"},
		{"dynamic index", "p:=new([4]int);q:=&p[1];i:=1;p[i]++;use(q)"},
		{"deferred pointer", "p:=cell();q:=p;defer use(q);use(p);p=cell()"},
		{"escaping alias", "p:=cell();q:=p;r:=returnAlias(q);use(p);p=cell();use(r)"},
		{"closure", "p:=cell();q:=p;f:=func()int{return *q};use(p);p=cell();_=f()"},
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

func TestSliceElementLoans(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Update(p,q *int){*p+=1;*q+=2}
func Inc(p *int){*p++}
func New()[]int{return make([]int,4096)}
func Sum(s []int)int{
	sum:=0
	for i:=range s{p:=&s[i];Inc(p);sum+=*p}
	return sum
}`)
	write(t, dir, "main.go", `package main
import (
	"example.org/check/leaf"
	"slices"
)
func local()bool{
	var s []int
	s=append(s,1,2,3)
	p:=&s[0]
	q:=&s[1]
	s[2]=9
	leaf.Update(p,q)
	s=append(s,s...)
	return s[3]==2&&s[4]==4&&s[5]==9
}
func factory()bool{
	s:=leaf.New()
	if len(s)!=4096{return false}
	p:=&s[2]
	q:=&s[1]
	leaf.Update(p,q)
	a:=slices.Clone(s)
	for i:=range a{
		v:=&a[i]
		leaf.Inc(v)
	}
	a=append(a,s...)
	return a[1]==3&&a[2]==2&&leaf.Sum(s)==4099
}
func main(){if local()&&factory(){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestBoundedElementLoans(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Update[T ~int](a,b *T){*a++;*b+=2}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 s:=make([]int,10)
 for i:=range 256{
  a:=&s[i&3]
  b:=&s[4+(i&3)]
  s[8+(i&1)]++
  leaf.Update(a,b)
 }
 for i:=range 4{
  if s[i]!=64||s[4+i]!=128{return}
 }
 if s[8]+s[9]==256{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestBoundedElementReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"alias", `both(&s[3],&s[i&3])`},
		{"overlap", `p:=&s[i&3];s[3]++;*p++`},
		{"offset", `p:=&s[i&3];q:=&s[3+(i&1)];both(p,q)`},
		{"read during index", `p:=&s[3];s[(s[3]&1)+4]++;*p++`},
		{"write during index", `p:=&s[3];s[(inc(&s[3])&1)+4]++;*p++`},
		{"growth", `p:=&s[i&3];s=append(s,i);*p++`},
		{"nested field", `both(&v[i&3].x,&v[3].x)`},
		{"array field", `both(&v[i&3].a[1],&v[3].a[1])`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type pair struct{x int;a [2]int}
func both(p,q *int){*p++;*q++}
func inc(p *int)int{*p++;return *p}
func main(){
 s:=make([]int,8)
 v:=make([]pair,8)
 _=len(s);_=len(v)
 for i:=range 128{_=i;`+tc.body+`}
}`)
			rejectProfiles(t, dir)
		})
	}
}

// The loan ends at the last evaluated operand. An arm reached by
// fallthrough skips the next case expression, including its side effects.
func TestConditionalReborrow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func next(p *int) int { *p++; return *p }
func step(p *int, want int) bool {return next(p)==want}
func test(n int) int {
	p:=new(int)
	q:=p
	if step(q,n) && step(p,2) {return *p}
	return -*p
}
func choice(n int) int {
	p:=new(int)
	q:=p
	switch {
	case step(q,n), step(p,n):
		fallthrough
	default:
		return *p
	case step(p,n):
		return -*p
	}
}
func tag(n int) int {
	p:=new(int)
	q:=p
	switch n {
	case next(q), next(p): return *p
	case next(p): return -*p
	}
	return 0
}
func or(n int) int {
	p:=new(int)
	q:=p
	if step(q,n) || (step(p,2) && step(p,3)) {return *p}
	return -1
}
func returned(n int) bool {
	p:=new(int)
	q:=p
	return !(step(q,n) && step(p,2))
}
func stored(n int) bool {
	p:=new(int)
	q:=p
	ok:=step(q,n) || step(p,2)
	return ok && *p==n
}
func once(n int) int {
	p:=new(int)
	q:=p
	for step(q,n) && step(p,2) {break}
	return *p
}
func main() {
	if returned(1) || !returned(0) || !stored(1) || !stored(2) || stored(3) {return}
	if once(1)!=2 || once(0)!=1 {return}
	if test(1)!=2 || test(0)!=-1 || or(1)!=1 || or(0)!=3 {return}
	if choice(1)!=1 || choice(2)!=2 || choice(3)!=-3 || choice(4)!=3 {return}
	if tag(1)!=1 || tag(2)!=2 || tag(3)!=-3 || tag(4)!=0 {return}
	println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestConditionalBorrowConflict(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"and", "if step(p)&&step(q){println(*p)}"},
		{"or", "if step(p)||step(q){println(*p)}"},
		{"nested", "if step(q)&&(step(p)||step(q)){println(*p)}"},
		{"loop", "for step(q)&&step(p){continue}"},
		{"switch", "switch {case step(p),step(q): println(*p)}"},
		{"fallthrough", "switch {case step(p):fallthrough; default:println(*q)}"},
		{"after stored result", "ok:=step(q)&&step(p);if ok{println(*q)}"},
		{"after branch", "if step(q)||step(p){println(*q)}"},
		{"same expression", "if add(step(q),step(p)){println(*p)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func step(p *int)bool{*p++;return *p<3}
func add(x,y bool)bool{return x&&y}
func main(){p:=new(int);q:=p;`+tc.body+`;println(*p)}`)
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("conflicting branch %v: %s", err, out)
			}
		})
	}
}
