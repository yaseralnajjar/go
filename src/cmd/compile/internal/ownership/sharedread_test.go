// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const sharedReadLibrary = `package leaf
func Get(p *int) int {return *p}
func Set(p *int) int {*p=41;return *p}
func Both(p,q *int) int {return *p+*q}
func Second(p,q *int) int {*q=42;return *p}
type Box struct{N int}
func(b *Box) Read()int{return b.N}
func(b *Box) Change()int{b.N++;return b.N}
`

const sharedReadSource = `package main
import "example.org/check/leaf"
func get(p *int)int{return *p}
func relay(p *int)int{return get(p)}
func imported(p *int)int{return leaf.Get(p)}
func mutate(p *int)int{return leaf.Set(p)}
func second(p,q *int)int{return leaf.Second(p,q)}
func both(p,q *int)int{return get(p)+get(q)}
func load[T ~int](p *T) T{return *p}
func inc[T ~int](p *T) T{*p++;return *p}
type box struct{N int}
func(b *box) Read()int{return b.N}
func(b *box) Change()int{b.N++;return b.N}
`

func TestSharedCalls(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"sibling calls", `p:=new(21);a,b:=p,p;if relay(a)+imported(b)!=42{return}`},
		{"sibling pair", `p:=new(21);a:=p;b:=p;if both(a,b)!=42||leaf.Both(b,a)!=42{return}`},
		{"sibling root", `p:=new(14);a,b:=p,p;if relay(a)+leaf.Get(b)+get(p)!=42{return};*p=7`},
		{"sibling triple", `p:=new(14);a,b,c:=p,p,p;if both(a,b)+load(c)!=42{return}`},
		{"sibling descendant", `p:=new(21);a,b:=p,p;c:=a;if get(c)+*b!=42{return}`},
		{"sibling projection", `p:=new(leaf.Box);p.N=21;a,b:=p,p;x:=&a.N;if leaf.Get(x)+b.Read()!=42{return}`},
		{"sibling methods", `p:=new(box);p.N=21;a,b:=p,p;if a.Read()+b.Read()!=42{return}`},
		{"sibling loop", `p:=new(7);s:=0;for range 3{a,b:=p,p;s+=leaf.Both(a,b)};if s!=42{return}`},
		{"sibling repeated", `p:=new(14);a,b:=p,p;if leaf.Both(a,a)+relay(b)!=42{return}`},
		{"sibling generations", `p:=new(1);a:=p;p=new(2);b:=p;leaf.Set(b);if *a+*p!=42{return}`},
		{"sibling early copy", `p:=new(21);a:=p;c:=a;b:=p;if leaf.Both(c,b)!=42{return}`},
		{"sibling parent", `p:=new(14);q:=p;r:=q;a,b:=r,r;if leaf.Both(a,b)+*p!=42{return}`},
		{"sibling field", `p:=new(leaf.Box);p.N=21;q:=&p.N;a,b:=q,q;if leaf.Both(a,b)!=42{return}`},
		{"sibling array", `p:=new([2]int);p[1]=21;q:=&p[1];a,b:=q,q;p[0]=1;if both(a,b)!=42{return}`},
		{"sibling slice", `s:=make([]int,2);s[1]=21;q:=&s[1];a,b:=q,q;if leaf.Both(a,b)!=42{return}`},
		{"sibling groups", `p:=new(10);q:=new(11);a,b,c,d:=p,q,p,q;if leaf.Both(a,b)+both(c,d)!=42{return}`},
		{"branch", `a:=new(int);b:=new(int);*a=21;*b=42;q:=a;if get(a)==21{q=b};if leaf.Get(a)+relay(b)!=63||get(q)!=42{return}`},
		{"both paths", `a:=new(int);b:=new(int);*a=21;*b=42;var q *int;for i:=range 8{if i&1==0{q=a}else{q=b};if leaf.Both(a,q)+get(b)!=84+21*(i&1){return}}`},
		{"write other path", `a:=new(int);b:=new(int);q:=a;if *a==0{q=b;mutate(a)}else{mutate(b)};if get(q)!=0||*a+*b!=41{return}`},
		{"write previous generation", `a:=new(int);b:=new(int);q:=a;mutate(q);q=b;if leaf.Get(b)!=get(q)||*a!=41{return}`},
		{"joined field", `p:=new(leaf.Box);r:=new(leaf.Box);p.N=21;q:=&r.N;if p.N==21{q=&p.N};if p.Read()+leaf.Get(q)!=42{return}`},
		{"read after replacement", `p:=new(int);*p=42;q:=p;p=new(int);if get(q)!=42||get(p)!=0{return}`},
		{"owner call", `p:=new(int);*p=21;q:=p;if get(p)+*q!=42{return}`},
		{"borrow call", `p:=new(int);*p=21;q:=p;if *p+get(q)!=42{return}`},
		{"two calls", `p:=new(int);*p=21;q:=p;if relay(p)+imported(q)!=42{return}`},
		{"one call", `p:=new(int);*p=21;q:=p;if both(p,q)!=42{return}`},
		{"import", `p:=new(int);*p=21;q:=p;if leaf.Both(q,p)!=42{return}`},
		{"repeat", `p:=new(int);*p=21;q:=p;if leaf.Both(q,q)+both(p,p)!=84{return}`},
		{"later write", `p:=new(int);*p=21;q:=p;if get(p)!=get(q){return};if mutate(p)!=41{return}`},
		{"disjoint branch", `p:=new(int);*p=21;q:=p;if *p==21{if get(q)!=21{return}}else{mutate(p)}`},
		{"loop", `p:=new(int);*p=21;q:=p;for range 10{if relay(q)+leaf.Get(p)!=42{return}}`},
		{"local method", `p:=new(box);p.N=21;q:=p;if p.Read()+q.Read()!=42{return};p.Change()`},
		{"imported method", `p:=new(leaf.Box);p.N=21;q:=p;if p.Read()+q.Read()!=42{return};p.Change()`},
		{"field", `p:=new(leaf.Box);p.N=21;q:=&p.N;if p.Read()+leaf.Get(q)!=42{return}`},
		{"generic", `p:=new(int);*p=21;q:=p;if load(q)+load(p)!=42{return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", sharedReadLibrary)
			write(t, dir, "main.go", sharedReadSource+"func main(){"+tc.body+`;println("ok")}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestSharedCallConflicts(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"one path writes", `a:=new(int);b:=new(int);q:=a;if *a==1{q=b};mutate(b);get(q)`},
		{"one path aliases", `a:=new(int);b:=new(int);q:=a;if *a==1{q=b};second(q,b)`},
		{"one path repeat", `a:=new(int);b:=new(int);q:=a;if *a==1{q=b};leaf.Second(a,a);relay(q)`},
		{"one path changes receiver", `a:=new(leaf.Box);b:=new(leaf.Box);q:=&a.N;if a.N==1{q=&b.N};a.Change();relay(q)`},
		{"loop writes", `a:=new(int);b:=new(int);q:=a;for i:=range 5{if i==1{q=b};get(q);mutate(b)}`},
		{"joined writes", `a:=new(int);b:=new(int);q:=a;if *a==1{q=b};imported(b);mutate(q)`},
		{"owner writes", `p:=new(int);q:=p;leaf.Set(p);get(q)`},
		{"borrow writes", `p:=new(int);q:=p;get(p);leaf.Set(q)`},
		{"transitive", `p:=new(int);q:=p;mutate(p);imported(q)`},
		{"repeated owner", `p:=new(int);q:=p;second(p,p);relay(q)`},
		{"repeated borrow", `p:=new(int);q:=p;relay(p);leaf.Second(q,q)`},
		{"one call", `p:=new(int);q:=p;second(q,p)`},
		{"backedge", `p:=new(int);q:=p;for range 2{relay(q);mutate(p)}`},
		{"deferred", `p:=new(int);q:=p;defer get(q);mutate(p)`},
		{"local method", `p:=new(box);q:=p;p.Read();q.Change()`},
		{"imported method", `p:=new(leaf.Box);q:=p;p.Change();q.Read()`},
		{"field", `p:=new(leaf.Box);q:=&p.N;p.Change();leaf.Get(q)`},
		{"generic", `p:=new(int);q:=p;load(p);inc(q)`},
		{"replaced", `p:=new(int);q:=p;mutate(p);p=new(int);get(q)`},
		{"retained", `p:=new(int);q:=p;f:=func(){get(q)};mutate(p);f()`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", sharedReadLibrary)
			write(t, dir, "main.go", sharedReadSource+"func main(){"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

// Any writing position invalidates sharing, even if the original
// pointer is never used after the second binding.
func TestSiblingCallConflicts(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"first", "p:=new(21);a,b:=p,p;println(mutate(a),get(b))"},
		{"last", "p:=new(21);a,b:=p,p;println(get(a),leaf.Set(b))"},
		{"repeated", "p:=new(21);a,b:=p,p;println(leaf.Second(a,a),get(b))"},
		{"third", "p:=new(14);a,b,c:=p,p,p;println(both(a,b),mutate(c))"},
		{"descendant", "p:=new(21);a,b:=p,p;c:=a;println(mutate(c),*b)"},
		{"projection", "p:=new(leaf.Box);a,b:=p,p;x:=&a.N;println(mutate(x),b.Read())"},
		{"method", "p:=new(leaf.Box);a,b:=p,p;println(a.Read(),b.Change())"},
		{"generic", "p:=new(21);a,b:=p,p;println(inc(a),load(b))"},
		{"owner", "p:=new(21);a,b:=p,p;leaf.Set(p);println(get(a),get(b))"},
		{"conditional", "p:=new(21);a,b:=p,p;if get(b)>0{mutate(a)};println(*b)"},
		{"early descendant", "p:=new(21);a:=p;c:=a;b:=p;println(mutate(c),get(b))"},
		{"through parent", "p:=new(21);q:=p;a,b:=q,q;println(leaf.Set(a),*b)"},
		{"through grandchild", "p:=new(21);q:=p;a,b:=q,q;r:=a;println(get(b),mutate(r))"},
		{"loop", "p:=new(21);a,b:=p,p;for range 2{get(a);mutate(b)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", sharedReadLibrary)
			write(t, dir, "main.go", sharedReadSource+"func main(){"+tc.body+"}")
			rejectProfilesWith(t, dir, "overlapping exclusive borrows in call")
		})
	}
}

// Require a valid ordinary program and a checked diagnostic in both
// compilation profiles. A compiler crash cannot serve as a rejection.
func rejectProfiles(t *testing.T, dir string) {
	t.Helper()
	rejectProfilesWith(t, dir, "ownership:")
}

func rejectProfilesWith(t *testing.T, dir, want string) {
	t.Helper()
	if out, err := build(t, dir); err != nil {
		t.Fatalf("ordinary: %v %s", err, out)
	}
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		out, err := build(t, dir, flags...)
		if err == nil || !strings.Contains(out, "ownership:") || !strings.Contains(out, want) || strings.Contains(out, "internal compiler error") || strings.Contains(out, "panic:") {
			t.Fatalf("expected ownership rejection %q for %v: %v %s", want, flags, err, out)
		}
	}
}
