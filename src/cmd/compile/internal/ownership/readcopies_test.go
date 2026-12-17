// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestSharedCopies(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"last copy", "p:=new(21);a,b:=p,p;return *a+*b"},
		{"source live", "p:=new(14);a:=p;b:=p;return *a+*b+*p"},
		{"parameter", "a,b:=x,x;return *a+*b"},
		{"three", "p:=new(14);a,b,c:=p,p,p;return *a+*b+*c"},
		{"loop", "p:=new(7);s:=0;for range 3{a,b:=p,p;s+=*a+*b};return s"},
		{"branch", "p:=new(21);a:=p;if n>0{b:=p;return *b+*a};return *p+*a"},
		{"last use", "p:=new(int);*p=21;a,b:=p,p;t:=*a+*b;*p=0;return *p+t"},
		{"independent", "p:=new(10);q:=new(11);a,b,c,d:=p,q,p,q;return *a+*b+*c+*d"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
 func run(x *int,n int)int{`+tc.body+`}
 func main(){x:=new(21);println(run(x,0),run(x,1))}
`)
			checkProfiles(t, dir, "42 42\n")
		})
	}
}

func TestSharedCopiesReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"first live", "a,b:=p,p;t:=*b;*p=1;return t+*a"},
		{"last live", "a,b:=p,p;t:=*a;*p=1;return t+*b"},
		{"write through sibling", "a,b:=p,p;*a=1;return *b"},
		{"replacement", "a,b:=p,p;t:=*a;p=new(1);return t+*b+*p"},
		{"third live", "a,b,c:=p,p,p;t:=*a+*b;*p=1;return *c+t"},
		{"call", "a,b:=p,p;write(a);return *b"},
		{"conditional", "a,b:=p,p;if n==0{*p=1};return *a+*b"},
		{"defer", "a,b:=p,p;defer write(a);return *b"},
		{"move", "a,b:=p,p;c:=make(chan *int,1);c<-a;return *b"},
		{"captured", "a,b:=p,p;f:=func(){*a=1};f();return *b"},
		{"parent access", "q:=p;a,b:=q,q;*q=1;return *a+*b"},
		{"owner access", "q:=p;a,b:=q,q;*p=1;return *a+*b"},
		{"send parent", "q:=p;a,b:=q,q;c:=make(chan *int,1);c<-q;return *a+*b"},
		{"send owner", "q:=p;a,b:=q,q;c:=make(chan *int,1);c<-p;return *a+*b"},
		{"backedge", "a,b:=p,p;t:=0;for range 2{t+=*a+*b;*p=1};return t"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
 func write(x *int){*x=1}
 func run(n int)int{p:=new(10);`+tc.body+`}
 func main(){println(run(0))}
`)
			rejectProfiles(t, dir)
		})
	}
}
