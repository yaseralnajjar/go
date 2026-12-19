// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"strings"
	"testing"
)

// Exercise the standard library declaration, including unused methods
// that manipulate links and cannot be admitted by this proof.
func TestRecordMethodList(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "container/list"
func main(){
	var a list.List
	b:=list.List{}
	if new(list.List).Len()==0 && a.Len()==0 && (*list.List).Len(&b)==0 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

const counterLibrary = `package leaf
type Counter struct { N int; Tag string; Pos struct{A [2]int}; Link *Counter; Data any }
func(c *Counter) Add(n int)int{c.N+=n;return c.N}
func(c *Counter) Sum(n *int)int{return c.N+*n}
func(c *Counter) Update(n *int)int{c.N++;return *n}
func(c *Counter) Touch(n *int)int{c.Pos.A[0]++;return *n}
func(c *Counter) Tie(){c.Link=c}
func(c *Counter) View()*Counter{return c.Link}
func(c *Counter) Count()int{return c.N}
func(c *Counter) Leak()int{return *(&c.N)}
func(c *Counter) Follow()int{return c.Link.N}
func(c *Counter) Run()int{defer func(){c.N++}();return c.N}
func(c *Counter) Store(p *int){c.Data=p}
`

func TestRecordMethod(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", counterLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	var x leaf.Counter
	x.N=1
	y:=leaf.Counter{}
	if x.Add(41)!=42 || x.Sum(&x.N)!=84 || y.Update(&x.N)!=42{return}
	p:=new(leaf.Counter)
	p.Pos.A[1]=2
	x.Pos.A[1]=1
	p.N=(*p).Pos.A[1]+x.Pos.A[1]
	q:=&leaf.Counter{N:4}
	r:=leaf.Counter{N:17}
	if p.Add(q.Count())!=7 || q.Add(p.N)!=11 || r.Count()!=17 {return}
	if (&leaf.Counter{N:10}).Sum(&r.N)!=27{return}
	if new(leaf.Counter).Add(2)==2 && y.Count()==1{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRecordMethodReject(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", counterLibrary)
	for _, tc := range []struct{ name, body string }{
		{"cycle", "x.Tie()"},
		{"pointer return", "_=x.View()"},
		{"follow link", "_=x.Follow()"},
		{"capture", "_=x.Run()"},
		{"project address", "_=x.Leak()"},
		{"store through interface", "n:=42;x.Store(&n)"},
		{"overlap", "_=x.Update(&x.N)"},
		{"copy", "y:=x;_=y.Count()"},
		{"take link", "_=x.Link"},
		{"update link", "x.Link=&x"},
		{"field init", "y:=leaf.Counter{Link:&x};_=y.Count()"},
		{"whole address", "p:=&x;_=p.Count()"},
		{"uninitialized", "var p *leaf.Counter;_=p.Count()"},
		{"implicit nil", "_=(*leaf.Counter)(nil).Count()"},
		{"named overlap", "p:=new(leaf.Counter);_=p.Update(&p.N)"},
		{"named cycle", "p:=new(leaf.Counter);_=p.Count();p.Link=p"},
		{"named alias", "p:=new(leaf.Counter);y:=p;_=y.Count()"},
		{"string store", `p:=new(leaf.Counter);_=p.Count();p.Tag="x"`},
		{"indirect store", `p:=new(leaf.Counter);_=p.Count();(*p).Tag="x"`},
		{"nested overlap", "p:=new(leaf.Counter);_=p.Touch(&p.Pos.A[0])"},
		{"nested pointer", "p:=new(leaf.Counter);_=p.Count();p.Link.N=1"},
		{"replace", "p:=new(leaf.Counter);p=new(leaf.Counter);_=p.Count()"},
		{"literal pointer", "_=(&leaf.Counter{Link:&x}).Count()"},
		{"new expression", "_=new(leaf.Counter{Link:&x}).Count()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\nfunc main(){var x leaf.Counter;_=x.Count();"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected rejection: %v %s", err, out)
			}
		})
	}
}

func TestOmittedMethodProof(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	write(t, dir, "leaf.go", counterLibrary+`
type N int
func(n N) Value() int{return int(n)}
func(n N) Other() int{return int(n)+1}
`)
	write(t, dir, "roots", "ownershiproots .Count .Value\n")
	write(t, dir, "cfg", "packagefile leaf=leaf.a\n")
	must(goTool, "tool", "compile", "-complete", "-ownership", "-pack", "-p", "leaf", "-importcfg", "roots", "-o", "leaf.a", "leaf.go")
	args := []string{"tool", "compile", "-complete", "-ownership", "-p", "user", "-importcfg", "cfg", "-o", "user.a", "user.go"}
	for _, call := range []string{"new(leaf.Counter).Add(3)", "leaf.N(4).Other()"} {
		write(t, dir, "user.go", "package user\nimport \"leaf\"\nfunc F()int{return "+call+"}")
		if out, err := run(goTool, args...); err == nil || !strings.Contains(out, "missing ownership summary") {
			t.Fatalf("%s: %v %s", call, err, out)
		}
	}
	write(t, dir, "user.go", "package user\nimport \"leaf\"\nfunc F()int{return new(leaf.Counter).Count()+leaf.N(4).Value()}")
	must(goTool, args...)
}

func TestDependencyMethods(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", counterLibrary+`
type N int
type view interface { Value() int }
func (n N) Value() int {return int(n)}
func (n N) helper() int {return int(n)+1}
func (n N) bump() int {return int(n)+2}
func (N) Omitted() int {return len(make(map[float64]int))}
func Static() int {return N(10).helper()}
func Dynamic() int {var v view=N(10);return v.Value()}
func Generic[T ~int](x T) int {return N(x).bump()}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type C = leaf.Counter
func main(){if leaf.Static()+leaf.Dynamic()+leaf.Generic(9)+count()==42{println("ok")}}`)
	const body = `package main
func count()int{p:=&C{N:10};return p.Count()}`
	write(t, dir, "other.go", body)
	checkProfiles(t, dir, "ok\n")
	// Changing only a file with no imports must invalidate the archive.
	write(t, dir, "other.go", strings.Replace(body, "return p.Count()", "p.Tie();return p.Count()", 1))
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "leaf/leaf.go:") || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
		t.Fatalf("unchecked receiver: %v %s", err, out)
	}
}

func TestReceiverFieldLoans(t *testing.T) {
	dir := setup(t)
	const pair = `
type Pair struct{ First, Middle, Last int }
func (p *Pair) Apply(q *int) int{ (*p).First++; p.Last++; return *q }
func (p *Pair) Overlap(q *int) int{p.Middle++; return *q}
func (p *Pair) Bump(q *int) int{*q++; return p.Last}
func mutate(p *Pair){p.Middle++}
func (p *Pair) Forward(q *int) int{mutate(p);return *q}
`
	write(t, dir, "leaf/leaf.go", counterLibrary+pair)
	const src = `package main
import "example.org/check/leaf"
` + pair + `
func main(){
	var p Pair
	q:=new(leaf.Pair)
	r:=&leaf.Counter{N:40}
	r.Pos.A[1]=1
	if r.Update(&r.Pos.A[1])!=1 || r.N!=41 {return}
	if p.Apply(&p.Middle)!=0 || p.Bump(&p.Middle)!=1 || p.Middle!=1{return}
	if q.Apply(&q.Middle)!=0 || q.Bump(&q.Middle)!=1 || q.Middle!=1{return}
	if p.First==1 && q.First==1 {println("ok")}
}`
	write(t, dir, "main.go", src)
	checkProfiles(t, dir, "ok\n")
	for _, test := range []string{"p.Apply(&p.Last)", "p.Apply(&p.First)", "q.Apply(&q.First)", "q.Apply(&q.Last)", "p.Forward(&p.Middle)", "q.Forward(&q.Middle)", "p.Bump(&p.Last)", "q.Bump(&q.Last)", "p.Overlap(&p.Middle)", "q.Overlap(&q.Middle)"} {
		write(t, dir, "main.go", strings.Replace(src, "p.Apply(&p.Middle)", test, 1))
		if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "overlapping exclusive borrows") {
			t.Fatalf("%s: %v %s", test, err, out)
		}
	}
}
