// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const aggregateLeaf = `package leaf
type ID [16]byte
type Pair struct { A,B uint64 }
func IDOf(n byte) ID {
	var a ID
	a[0],a[15]=n,n+1
	return a
}
func Read(p *ID)ID{return *p}
func Ends(n byte)(ID,bool){
	return IDOf(n),n!=0
}
func Head(x ID)byte{return x[0]}
func Add(x,y uint64)Pair{return Pair{A:x+y,B:x}}
func Double(p Pair)(r Pair){r.A=p.A*2;r.B=p.B*2;return}
func Identity[T ~[16]byte](x T)T{return x}
`

func TestAggregateResults(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", aggregateLeaf)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Next(n byte)(leaf.ID,bool){return leaf.Ends(n+1)}
func Value(n byte)leaf.ID{return leaf.IDOf(n)}
`)
	write(t, dir, "main.go", `package main
import ("example.org/check/leaf";"example.org/check/mid")
func main(){
	id:=leaf.IDOf(9)
	if id!=mid.Value(9) || id==leaf.IDOf(10){return}
	copy:=leaf.Read(&id)
	id[0]=0
	if copy[0]!=9 || copy[15]!=10 || leaf.Head(leaf.IDOf(7))!=7{return}
	t,ok:=mid.Next(7)
	if !ok || t[0]!=8 || t[15]!=9{return}
	_,ok=mid.Next(255)
	if ok{return}
	a:=leaf.Add(4,5)
	b:=leaf.Double(a)
	a.A=0
	if b.A!=18 || b.B!=8{return}
	if leaf.Identity(copy)!=leaf.IDOf(9){return}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestAggregateReturnOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Page [16]uint64
func change(p *Page){p[0]=99}
func snapshot(v uint64)Page{
	p:=new(Page)
	p[0]=v
	defer change(p)
	return *p
}
func pair(v uint64)(Page,Page){
	p:=new(Page)
	p[0]=v
	defer change(p)
	return *p,Page{1:v+1}
}
func main(){
	a:=snapshot(11)
	b,c:=pair(12)
	if a[0]==11 && b[0]==12 && c[1]==13{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestBorrowedArrayResult(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func value()[4]int{p:=new([4]int);q:=p;q[0]++;return *p}
func main(){
    a:=value()
    if a[0]==1{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRejectAggregateResults(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"width", "func value()(a [129]byte){return}"},
		{"pointer", "type T struct{P *int};func value(p *int)T{return T{p}}"},
		{"nested pointer", "type T [1]struct{P *int};func value(p *int)(T,bool){return T{{p}},true}"},
		{"slice", "type T struct{B []byte};func value(b []byte)T{return T{b}}"},
		{"moved", "func value(a *[4]int)[4]int{p:=new([4]int);q:=p;z:=*p;q[0]++;return z}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.source+"\nfunc main(){}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected rejection: %v %s", err, out)
			}
		})
	}
}

func TestFallibleAggregateResults(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", aggregateLeaf+`
func (x ID) With(n byte)ID{x[0]=n;return x}
func Check(x ID,n int) ID{
	if n==0{panic("zero")}
	return x.With(byte(n))
}
func PairOf(n int)(ID, bool){
	x:=Check(IDOf(7),n)
	return x,true
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(n int)(status int){
	x:=leaf.IDOf(4)
	ok:=false
	defer func(){if recover()!=nil && x[0]==4 && !ok{status=42}}()
	y:=leaf.Check(x,n)
	x,ok=leaf.PairOf(n-1)
	if ok && y[0]==2 && y[15]==5 && x[0]==1 && x[15]==8 {status=23}
	return
}
func main(){
	id:=leaf.IDOf(7)
	if id.With(3)==leaf.IDOf(3) || id[0]!=7{return}
	if run(0)==42 && run(1)==42 && run(2)==23{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestAggregateRecovery(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type ID [16]byte
func read(n byte)(x ID){
	x[0]=3
	defer func(){if recover()!=nil{x[1]=x[0]+n}}()
	x[0]++
	panic("fail")
}
func main(){v:=read(1);if v[0]==4 && v[1]==5{println("ok")}}
`)
	checkProfiles(t, dir, "ok\n")
}

func TestAggregateErrorResult(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "errors"
type ID [16]byte
func parse(s string)(ID,error){
	var id ID
	if len(s)!=16{return id,errors.New("length")}
	for i:=range 16{id[i]=s[i]}
	return id,nil
}
func main(){
	id,err:=parse("abcdefghijklmnop")
	if err!=nil || id[0]!='a' || id[15]!='p'{return}
	bad,e:=parse("short")
	if e!=nil && e.Error()=="length" && bad==(ID{}){println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestCopiedArrayBorrow(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		reject     bool
	}{
		{"index", "q:=p;q[0]+=2;return p[0]", false},
		{"explicit", "q:=p;(*q)[0]+=2;return p[0]", false},
		{"variable", "q:=p;for i:=range 2{q[i]++};return p[0]+p[1]", false},
		{"shared", "q:=p;x:=p[0];return q[1]+x+2", false},
		{"overlap", "q:=p;p[0]++;q[0]++;return p[0]", true},
		{"reverse overlap", "q:=p;q[0]++;p[0]++;return q[0]", true},
		{"stale", "q:=p;p[0]++;p=page();return q[0]", true},
		{"stale address", "q:=p;r:=&q[0];p[0]++;p=page();return *r", true},
		{"retained address", "q:=p;defer use(&q[0]);p[0]++;p=page();return p[0]", true},
		{"header", "q:=p;s:=q[:];p=page();return s[0]", true},
		{"defer source", "q:=p;defer use(&p[0]);q[0]++;return p[0]", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func page()*[4]int{p:=new([4]int);p[0]=40;return p}
func use(p *int){*p++}
func run()int{p:=page();`+tc.body+`}
func main(){if run()==42{println("ok")}}`)
			if !tc.reject {
				checkProfiles(t, dir, "ok\n")
				return
			}
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected rejection %v: %v %s", flags, err, out)
				}
			}
		})
	}
}

// A copied array pointer still refers to its input. The importer
// must see a write through the copy, including in a deferred call.
func TestCopiedArrayEffects(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		reject     bool
	}{
		{"read", "q:=p;return q[0]+*v", false},
		{"both", "q:=p;return q[0]+p[0]", false},
		{"write", "q:=p;q[0]++;return *v", true},
		{"explicit write", "q:=p;(*q)[0]++;return *v", true},
		{"assignment", "q:=p;q[0],q[1]=1,2;return *v", true},
		{"forward", "q:=p;bump(q);return *v", true},
		{"deferred", "defer bump(p);q:=p;return q[0]+*v", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
func bump(p *[4]int){p[0]++}
//go:noinline
func Act(p *[4]int,v *int)int{`+tc.body+"}")
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){p:=new([4]int);p[0]=21;println(leaf.Act(p,&p[0]))}`)
			if tc.reject {
				rejectProfiles(t, dir)
			} else {
				checkProfiles(t, dir, "42\n")
			}
		})
	}
}
