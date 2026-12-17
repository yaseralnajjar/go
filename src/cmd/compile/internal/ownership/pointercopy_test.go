// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const copyHelpers = `
type pair struct{a,b int}
type box struct{ padding int; a [2]pair }
func pairOf(i int)*pair{p:=new(pair);p.a=i;return p}
func cell(i int)*int{return new(i)}
func read(p *int)int{return *p}
func write(p *int){*p++}
func step[T ~int](p *T){*p++}
func choose()bool{return true}
`

// A descendant needs access to its immediate source and to every
// earlier loan. After its last use each source may be used again.
func TestPointerCopy(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"owner", "p:=cell(12);q:=p;r:=q;*r+=30;if *p!=42{return}"},
		{"successive writes", "p:=cell(38);q:=p;r:=q;s:=r;*s++;*r++;*q++;*p++;if *p!=42{return}"},
		{"read sharing", "p:=cell(14);q:=p;r:=q;if *p+*q+*r!=42{return}"},
		{"call sharing", "p:=cell(14);q:=p;r:=q;if read(p)+read(q)+read(r)!=42{return}"},
		{"generic", "p:=cell(40);q:=p;r:=q;step(r);write(q);if *p!=42{return}"},
		{"siblings", "p:=cell(40);q:=p;r:=q;*r++;s:=q;*s++;if *p!=42{return}"},
		{"branches", "p:=cell(41);q:=p;if choose(){r:=q;*r++}else{*q++};if *p!=42{return}"},
		{"loop", "p:=cell(39);for range 3{q:=p;r:=q;*r++};if *p!=42{return}"},
		{"copy then field", "p:=new(pair);q:=p;r:=&q.b;p.a=12;*r=30;if p.a+p.b!=42{return}"},
		{"copy then array", "p:=new([2]int);q:=p;r:=&q[1];p[0]=12;*r=30;if p[0]+p[1]!=42{return}"},
		{"nested offsets", "p:=new(box);q:=&p.a[1];r:=&q.b;s:=r;p.a[0].b=12;p.a[1].a=20;*s=10;if p.a[0].b+p.a[1].a+p.a[1].b!=42{return}"},
		{"nested selection", "p:=new(box);q:=p;r:=&q.a[1].b;p.a[1].a=12;*r=30;if p.a[1].a+p.a[1].b!=42{return}"},
		{"new generation", "p:=pairOf(40);q:=p;r:=&q.a;p=pairOf(2);if *r!=q.a||*r+p.a!=42{return}"},
		{"branch split", "p:=pairOf(40);q:=p;if choose(){r:=&q.b;p.a++;step(r)}else{q.a+=2};if p.a+p.b!=42{return}"},
		{"replace after read", "p:=pairOf(40);q:=p;r:=&q.a;*r++;p=pairOf(p.a+1);if p.a!=42{return}"},
		{"field siblings", "p:=new(pair);q:=p;r:=&q.b;s:=&q.a;*s=12;*r=30;if p.a+p.b!=42{return}"},
		{"field backedge", "p:=new(pair);for range 3{q:=p;r:=&q.b;p.a++;*r+=13};if p.a+p.b!=42{return}"},
		{"field shared", "p:=new(pair);p.a=21;q:=p;r:=&q.a;if read(r)+p.a!=42{return}"},
		{"move then field", "p:=new(pair);q:=p;r:=&q.a;*r=42;if q.a!=42{return}"},
		{"field", "p:=new(pair);q:=&p.a;r:=q;p.b=2;*r=40;if p.a+p.b!=42{return}"},
		{"array", "p:=new([2]int);q:=&p[1];r:=q;p[0]=2;*r=40;if p[0]+p[1]!=42{return}"},
		{"slice", "p:=make([]int,2);q:=&p[1];r:=q;p[0]=2;*r=40;if p[0]+p[1]!=42{return}"},
		{"move then borrow", "p:=cell(41);q:=p;r:=q;*r++;if *q!=42{return}"},
		{"restore source", "p:=cell(40);q:=p;r:=q;p=cell(2);if *r+*p!=42{return}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+copyHelpers+"func main(){"+tc.body+";println(\"ok\")}")
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestPointerCopyReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"shared field", "p:=pairOf(21);q:=&p.a;a,b:=q,q;p.a=1;println(read(a),read(b))"},
		{"shared array", "p:=new([2]int);q:=&p[1];a,b:=q,q;p[1]++;println(read(a),read(b))"},
		{"shared slice", "s:=make([]int,2);q:=&s[1];a,b:=q,q;s=append(s,1);println(read(a),read(b))"},
		{"root write", "p:=cell(1);q:=p;r:=q;*p++;println(*r)"},
		{"parent write", "p:=cell(1);q:=p;r:=q;*q++;println(*r,*p)"},
		{"descendant write", "p:=cell(1);q:=p;r:=q;println(*p);*r++"},
		{"read then writer", "p:=cell(1);q:=p;r:=q;_=read(p);write(r)"},
		{"write then reader", "p:=cell(1);q:=p;r:=q;write(p);_=read(r)"},
		{"generic writer", "p:=cell(1);q:=p;r:=q;println(*p);step(r)"},
		{"branch", "p:=cell(1);q:=p;r:=q;if choose(){*p++};println(*r)"},
		{"backedge", "p:=cell(1);q:=p;r:=q;for range 2{println(*r);*p++}"},
		{"copy then field", "p:=new(pair);q:=p;r:=&q.b;p.b=12;println(*r)"},
		{"copy then array", "p:=new([2]int);q:=p;r:=&q[1];p[1]=12;println(*r)"},
		{"nested offsets", "p:=new(box);q:=&p.a[1];r:=&q.b;s:=r;p.a[1].b=12;println(*s)"},
		{"nested selection", "p:=new(box);q:=p;r:=&q.a[1].b;p.a[1].b=12;println(*r)"},
		{"field siblings", "p:=new(pair);q:=p;r:=&q.b;s:=&q.b;*s=12;println(*r,p.b)"},
		{"field backedge", "p:=new(pair);q:=p;r:=&q.b;for range 2{println(*r);p.b++}"},
		{"field shared writer", "p:=new(pair);q:=p;r:=&q.a;println(p.a);write(r)"},
		{"replace while borrowed", "p:=pairOf(40);q:=p;r:=&q.a;p=pairOf(p.a+1);*r++;println(*r,q.a,p.a)"},
		{"branch overlap", "p:=pairOf(40);q:=p;r:=&q.a;if choose(){p.a++};println(*r)"},
		{"sibling escape", "p:=cell(0);q:=p;r:=q;s:=q;c:=make(chan *int,1);c<-s;println(*r,*p)"},
		{"field", "p:=new(pair);q:=&p.a;r:=q;p.a=1;println(*r)"},
		{"slice", "p:=make([]int,2);q:=&p[1];r:=q;p[1]=1;println(*r)"},
		{"slice growth", "p:=make([]int,2);q:=&p[1];r:=q;p=append(p,3);println(*r)"},
		{"send", "p:=cell(1);q:=p;r:=q;c:=make(chan *int,1);c<-r;println(*p)"},
		{"capture", "p:=cell(1);q:=p;r:=q;f:=func(){*r++};*p++;f()"},
		{"defer", "p:=cell(1);q:=p;r:=q;defer write(r);*p++"},
		{"root moved", "p:=cell(1);q:=p;r:=q;c:=make(chan *int,1);c<-p;println(*r)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+copyHelpers+"func main(){"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			rejectProfiles(t, dir)
		})
	}
}

// Read-only effects must follow a chain through an imported parameter
// and a generic wrapper. A writer must not be mistaken for a reader.
func TestPointerCopyCalls(t *testing.T) {
	for _, tc := range []struct {
		name, expr string
		reject     bool
	}{
		{"read", "leaf.Read(p)+leaf.Read(r)", false},
		{"write after last", "leaf.Inc(r)", false},
		{"shared writer", "leaf.Read(p)+leaf.Inc(r)", true},
		{"root writer", "leaf.Inc(p)+leaf.Read(r)", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
func Read[T ~int](p *T)T{return *p}
func Inc[T ~int](p *T)T{*p+=21;return *p}
`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func compute(p *int)int{q:=p;r:=q;return `+tc.expr+`}
func main(){p:=new(21);if compute(p)==42{println("ok")}}
`)
			if tc.reject {
				if out, err := build(t, dir); err != nil {
					t.Fatalf("ordinary build: %v %s", err, out)
				}
				rejectProfiles(t, dir)
			} else {
				checkProfiles(t, dir, "ok\n")
			}
		})
	}
}
