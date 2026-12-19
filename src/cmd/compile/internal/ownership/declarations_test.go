// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestBorrowDecls(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"heap", "x:=new(40);q,v:=x,2;*q+=v;return *x"},
		{"parameter", "v,q:=2,p;*q+=v;return *p"},
		{"stack", "x:=40;q,v:=&x,2;*q+=v;return x"},
		{"pair", "x:=new(40);y:=new(2);a,b:=x,y;*a,*b=*b,*a;return *x+*y"},
		{"fields", "var x struct{a,b int};a,b:=&x.a,&x.b;*a=40;*b=2;update(a,b);return x.a"},
		{"elements", "var x [4]int;i,j:=n&1,2+(n&1);a,b:=&x[i],&x[j];*a=40;*b=2;update(a,b);return x[i]"},
		{"slices", "s:=make([]int,1);t:=make([]int,1);a,b:=s,t;a[0],b[0]=40,2;return s[0]+t[0]"},
		{"growth", "s:=make([]int,1);a,v:=s,42;s=append(s,v);a[0]=1;return s[0]+s[1]"},
		{"mixed", "x:=new(40);s:=make([]int,1);a,b,v:=x,s,2;b[0]=v;*a+=b[0];return *x+s[0]-2"},
		{"move", "x:=new(40);a,v:=x,2;x=new(v);return *a+*x"},
		{"shadow", "x:=new(40);if n!=0{x,v:=x,2;*x+=v};return *x"},
		{"loop", "x:=new(36);for i:=range 4{a,v:=x,i;*a+=v};return *x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", "package leaf\nfunc Update(a,b *int){*a+=*b}")
			write(t, dir, "main.go", `package main
 import "example.org/check/leaf"
 func update(a,b *int){leaf.Update(a,b)}
 func run(p *int,n int)int{`+tc.body+` }
 func main(){x:=new(40);y:=new(40);println(run(x,-1),run(y,2))}
`)
			checkProfiles(t, dir, "42 42\n")
		})
	}
}

func TestBorrowDeclsReject(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"same cell", "x:=10;a,b:=&x,&x;update(a,b)", "overlapping exclusive borrows"},
		{"overlap", "var x [4]int;i:=n&1;a,b:=&x[i],&x[0];update(a,b)", "overlapping exclusive borrows"},
		{"duplicate transfer", "p:=new(40);a,b:=p,p;c:=make(chan *int,2);c<-a;c<-b", "cannot move a borrow or a moved owner"},
		{"duplicate owner", "p:=new(40);a,b:=p,p;update(a,b)", "overlapping exclusive borrows in call"},
		{"after send", "p:=new(40);q,v:=p,2;c:=make(chan *int,1);c<-q;println(*p,v)", "expected a live owner"},
		{"escape", "x:=40;q,v:=&x,2;c:=make(chan *int,1);*q+=v;c<-q", "local pointer borrow"},
		{"existing", "p:=new(40);var q *int;q,v:=p,2;*q+=v;println(*p)", "expected a live owner"},
		{"call", "p:=new(40);q,v:=p,side(p);*q+=v;println(*p)", "expected a live owner"},
		{"unproved index", "var x [4]int;i:=n;a,b:=&x[i],&x[2];update(a,b)", "pointer replacement"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
 func update(a,b *int){*a+=*b}
 func side(p *int)int{*p=20;return 2}
 func run(n int){`+tc.body+`}
 func main(){run(1)}
`)
			rejectProfilesWith(t, dir, tc.want)
		})
	}
}
