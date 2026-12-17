// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// Copying a stack address must preserve both the location and its
// overlap with later arguments, even when the original pointer is dead.
func TestLocalPointerCopy(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"scalar", "x:=42;p:=&x;q:=p;return *q"},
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
		{"owner overlap", "x:=1;p:=&x;q:=p;r:=q;leaf.Update(r,&x)", "overlapping exclusive borrows"},
		{"siblings", "x:=1;p:=&x;q:=p;r:=p;leaf.Update(q,r)", "overlapping exclusive borrows"},
		{"same field", "var x pair;p:=&x.b;q:=p;r:=q;leaf.Update(r,&x.b)", "overlapping exclusive borrows"},
		{"array", "var x [2]int;p:=&x[1];q:=p;leaf.Update(&x[1],q)", "overlapping exclusive borrows"},
		{"dynamic index", "var x [2]int;i:=n&1;p:=&x[i];q:=p;leaf.Update(q,&x[0])", "overlapping exclusive borrows"},
		{"defer", "x:=1;p:=&x;q:=p;defer leaf.Read(q)", "local pointer borrow"},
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
