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

// All the destinations are fresh. The general lifetime analysis must
// see each binding, including when the source shadows an outer name.
func TestIndependentDecls(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"literals", "a,b:=[]int{n,1},[]int{n+1,3};a[1]+=b[0];println(a[0],a[1],b[1])"},
		{"lengths", "a:=[]int{n,2};b,c:=make([]int,len(a)),make([]int,0,len(a));println(len(b),len(c),cap(c))"},
		{"maps", "a,b:=map[int]int{n:20},map[int]int{2:22};println(a[n]+b[2])"},
		{"make", "a,b:=make(map[int]int),make(map[int]int);a[n]=20;b[2]=22;println(a[n]+b[2])"},
		{"channels", "c,a:=make(chan int,1),[]int{42};c<-a[0];println(<-c)"},
		{"mixed", "s,p,m:=[]int{42},new(int),make(map[int]int);*p=s[0];m[n]=*p;println(m[n])"},
		{"shadow", "if n>0{s,n:=[]int{n},n+2;println(s[0],n)};println(n)"},
		{"loop", "for i:=range 4{a,b:=[]int{n+i},[]int{n-i};println(a[0],b[0])}"},
		{"selection", "a,b:=make([]byte,131073),make([]byte,147457);p:=a;if n>0{p=b};q:=p;r:=q;r[131072]=1;println(a[131072],b[131072])"},
		{"capacity", "a,b:=make([]int,0,4),make([]int,1,7);p:=a;if n>0{p=b};q:=p;r:=q[:4];r[3]=n;println(len(q),len(r),r[3])"},
		{"subslice", "a,b:=[]int{n,2,3,4},[]int{n,6,7,8,9};p:=a;if n>0{p=b};q:=p[1:4:4];r:=q[1:];r[0]++;println(len(p),len(q),cap(q),r[0],len(r))"},
		{"shared header", "a,b:=[]int{1},[]int{2};p:=a;if n>0{p=b};q:=p[:];x:=len(p)+cap(a);q[0]=n;println(x,q[0])"},
		{"guard", "a,b:=[]int{n},[]int{1,2};p:=a;if n>0{p=b};if len(p)>1{q:=p;println(q[1])}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc run(n int){"+tc.body+"}\nfunc main(){run(0);run(3)}")
			compareAppendOutput(t, dir)
			compareAppendOutput(t, dir, "-gcflags=all=-N -l")
		})
	}
}

func TestIndependentDeclsReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"length", "a,b:=[]int{1,2},[]int{3};p:=a;if flag{p=b};q:=p;r:=q;println(r[1])"},
		{"spare", "a,b:=make([]int,1,2),make([]int,2,4);p:=a;if flag{p=b};q:=p;println(q[1])"},
		{"capacity", "a,b:=make([]int,0,3),make([]int,1,4);p:=a;if flag{p=b};q:=p;println(len(q[:4]))"},
		{"shortened", "a,b:=[]int{1,2},[]int{3,4};var p []int;if flag{a=a[:1];p=a}else{p=b};q:=p;println(q[1])"},
		{"uninitialized", "a,b:=[]int{1},[]int{2};var p []int;if flag{p=a}else if a[0]==2{p=b};q:=p;println(q[0])"},
		{"changed header", "a,b:=[]int{1,2},[]int{3};p:=a;if len(p)>1{p=b;q:=p;println(q[1])}"},
		{"parent store", "a,b:=[]int{1},[]int{2};p:=a;if flag{p=b};r:=p[:1];p[0]=2;println(r[0])"},
		{"sibling view", "a,b:=[]int{1},[]int{2};p:=a;if flag{p=b};r:=p[:1];s:=p[:1];s[0]=42;println(r[0])"},
		{"clipped", "a,b:=[]int{1,2},[]int{1,2,3};p:=a;if flag{p=b};q:=p[:1:1];r:=q[:2];println(len(r))"},
		{"offset", "a,b:=[]int{1,2},[]int{1,2,3};p:=a;if flag{p=b};q:=p[1:];println(q[1])"},
		{"call", "a,b:=[]int{side()},[]int{1};println(a[0],b[0])"},
		{"reuse", "a:=[]int{1};a,b:=[]int{2},[]int{3};println(a[0],b[0])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc side()int{println(0);return 1}\nfunc run(flag bool){"+tc.body+"}\nfunc main(){run(true)}")
			rejectProfiles(t, dir)
		})
	}
}
