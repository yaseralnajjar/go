// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// Copying a stack address must preserve both the location and its
// overlap with later arguments, even when the original pointer is dead.
func TestLocalPointerCopy(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"array field", "var x struct{a [2]pair};p:=&x;q:=p;p.a[1].b=40;q.a[1].b+=2;return x.a[1].b"},
		{"field array", "var x struct{a [2][3]int};p:=&x;p.a[1][2]=42;return p.a[1][2]"},
		{"address of dereference", "x:=40;p:=&x;q:=&*p;*q+=2;return x"},
		{"named address", "type ref *int;x:=40;var p ref=&x;*p+=2;return x"},
		{"named indexed address", "type ref *int;var x [2]pair;i:=n&1;var p ref=&x[i].a;*p=42;return x[n&1].a"},
		{"converted fields", "type ref *int;var x [2]pair;i:=n&1;p:=&x[i];p.a=40;p.b=2;return leaf.Update((*int)(ref(&p.a)),(*int)(ref(&p.b)))"},
		{"named pointer", "type ref *int;x:=40;p:=&x;var q ref=p;r:=(*int)(q);*r+=2;return *p"},
		{"field through pointer", "var x pair;p:=&x;q:=p;r:=&q.a;*r=42;return x.a"},
		{"nested field through pointer", "var x struct{a,b pair};p:=&x.b;q:=&p.a;r:=q;*r=42;return x.b.a"},
		{"offset through pointer", "var x [2]pair;p:=&x[1];q:=&p.a;r:=&p.b;*q=40;*r=2;return leaf.Update(q,r)"},
		{"array through pointer", "var x [2][3]int;p:=&x[1];q:=&p[0];r:=&p[1];*q=40;*r=2;return leaf.Update(q,r)"},
		{"index through pointer", "var x [2][3]int;i:=n&1;p:=&x[1];q:=&p[i];r:=q;*r=42;return x[1][n&1]"},
		{"independent rows", "var x [2][3]int;i:=n&1;p:=&x;q:=&p[0][i];r:=&p[1][i];*q=40;*r=2;return leaf.Update(q,r)"},
		{"variable row", "var x [2]pair;i:=n&1;p:=&x[i];q:=&p.b;r:=q;*r=42;return x[n&1].b"},
		{"variable row disjoint", "var x [2][2]pair;i:=n&1;p:=&x[1][i];q:=&p.b;r:=&x[0][0].a;*q=40;*r=2;return leaf.Update(q,r)"},
		{"scalar", "x:=42;p:=&x;q:=p;return *q"},
		{"deferred copy", "x:=42;p:=&x;q:=p;defer leaf.Read(q);return *p"},
		{"assignment", "x:=20;p:=&x;var q *int=p;*q++;return *p+x"},
		{"siblings", "x:=40;p:=&x;q:=p;r:=p;*r++;*q++;return *p"},
		{"shadow", "x:=40;p:=&x;q:=p;{x:=2;p:=&x;r:=p;*q+=*r};return x"},
		{"field", "var x pair;p:=&x.b;q:=p;r:=q;*q=40;return leaf.Add(r,2)"},
		{"record", "var x pair;p:=&x;q:=p;r:=q;p.b=40;q.a=2;return r.a+x.b"},
		{"replace record", "var x pair;p:=&x.b;q:=p;x=pair{b:42};return leaf.Read(q)"},
		{"array", "var x [3]int;p:=&x[1];q:=p;*q=40;return leaf.Add(p,2)"},
		{"indexed", "var x [2]int;i:=n&1;p:=&x[i];q:=p;*q=42;return x[n&1]"},
		{"constant index", "var x [2]int;i:=1;p:=&x[i];q:=p;*q=40;x[0]=2;return leaf.Update(q,&x[0])"},
		{"disjoint", "var x [2]pair;p:=&x[1].a;q:=p;r:=&x[0].a;s:=r;*s=40;*q=2;return leaf.Update(s,q)"},
		{"shared", "x:=21;p:=&x;q:=p;r:=q;return leaf.Sum(p,r)"},
		{"generic", "x:=40;p:=&x;q:=p;r:=q;step(r);step(q);return *p"},
		{"branch", "x:=40;p:=&x;if q:=p;*q==40{r:=q;*r+=2};return *p"},
		{"loop", "x:=0;p:=&x;for range 21{q:=p;r:=q;leaf.Add(r,2)};return x"},
		{"closure frame", "return func()int{x:=42;p:=&x;q:=p;return *q}()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", scalarAccess)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type pair struct{a,b int}
func step[T ~int](p *T){*p++}
func run(n int)int{ `+tc.body+` }
func main(){x:=run(0);if leaf.Read(&x)==42&&run(1)==42{println("ok")}}
`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestLocalPointerCopyReject(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"nested array escape", "var x struct{a [2]pair};p:=&x;return &p.a[1].b", "local pointer borrow"},
		{"nested overlap", "var x struct{a,b pair};p:=&x.b;q:=&p.a;r:=q;leaf.Update(r,&x.b.a)", "overlapping exclusive borrows"},
		{"array overlap", "var x [2][3]int;p:=&x[1];q:=&p[2];r:=q;leaf.Update(r,&x[1][2])", "overlapping exclusive borrows"},
		{"uncertain column", "var x [2][3]int;i:=n&1;p:=&x[1];q:=&p[i];r:=q;leaf.Update(r,&x[1][1])", "overlapping exclusive borrows"},
		{"unknown bounds", "var x [2][3]int;p:=&x[1];q:=&p[n];println(*q)", "local pointer borrow requires a stable field or array element"},
		{"double index", "var x [2][3]int;i:=n&1;p:=&x[i];q:=&p[i];println(*q)", "pointer binding requires a fresh owner"},
		{"two range indices", "var x [2][3]int;for i:=range 2{p:=&x[i];q:=&p[i];println(*q)}", "pointer binding requires a fresh owner"},
		{"double index through copy", "var x [2][3]int;i:=n&1;p:=&x[i];r:=p;q:=&r[i];println(*q)", "pointer binding requires a fresh owner"},
		{"uncertain row", "var x [2]pair;i:=n&1;p:=&x[i];q:=&p.a;r:=q;leaf.Update(r,&x[1].a)", "overlapping exclusive borrows"},
		{"named index", "type ref *int;var x [2]int;var p ref=&x[n];*p=42", "local pointer borrow requires a stable field or array element"},
		{"converted overlap", "type ref *int;var x pair;p:=&x;leaf.Update((*int)(ref(&p.a)),&x.a)", "overlapping exclusive borrows"},
		{"named overlap", "type ref *int;x:=40;p:=&x;var q ref=p;r:=(*int)(q);leaf.Update(p,r)", "overlapping exclusive borrows"},
		{"escape derived field", "var x pair;p:=&x;q:=&p.b;return q", "local pointer borrow"},
		{"escape conversion", "type ref *int;x:=40;p:=&x;var q ref=p;return q", "local pointer borrow"},
		{"capture derived field", "var x pair;p:=&x;q:=&p.a;f:=func()int{return *q};println(f())", "cannot be captured"},
		{"owner overlap", "x:=1;p:=&x;q:=p;r:=q;leaf.Update(r,&x)", "overlapping exclusive borrows"},
		{"siblings", "x:=1;p:=&x;q:=p;r:=p;leaf.Update(q,r)", "overlapping exclusive borrows"},
		{"same field", "var x pair;p:=&x.b;q:=p;r:=q;leaf.Update(r,&x.b)", "overlapping exclusive borrows"},
		{"array", "var x [2]int;p:=&x[1];q:=p;leaf.Update(&x[1],q)", "overlapping exclusive borrows"},
		{"dynamic index", "var x [2]int;i:=n&1;p:=&x[i];q:=p;leaf.Update(q,&x[0])", "overlapping exclusive borrows"},
		{"deferred copy overlap", "x:=1;p:=&x;q:=p;defer leaf.Update(q,p)", "overlapping exclusive borrows"},
		{"goroutine", "x:=1;p:=&x;q:=p;go leaf.Read(q)", "local pointer borrow"},
		{"send", "x:=1;p:=&x;q:=p;r:=q;c:=make(chan *int,1);c<-r", "local pointer borrow"},
		{"capture copy", "x:=1;p:=&x;q:=p;f:=func()int{return *q};println(f())", "cannot be captured"},
		{"capture root", "x:=1;p:=&x;q:=p;f:=func()int{return x};println(f(),*q)", "cannot be captured"},
		{"reassign copy", "x,y:=1,2;p:=&x;q:=p;q=&y;println(*q)", "local pointer borrow"},
		{"reassign source", "x,y:=1,2;p:=&x;q:=p;p=&y;println(*q,*p)", "local pointer borrow"},
		{"address", "x:=1;p:=&x;q:=p;r:=&q;println(**r)", "local pointer borrow"},
		{"return", "x:=1;p:=&x;q:=p;return q", "local pointer borrow"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", scalarAccess)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type pair struct{a,b int}
func run(n int)*int{ `+tc.body+`;return new(int)}
func main(){p:=run(0);println(leaf.Read(p))}
`)
			rejectProfilesWith(t, dir, tc.want)
		})
	}
}
