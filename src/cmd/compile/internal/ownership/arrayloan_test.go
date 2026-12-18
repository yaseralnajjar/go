// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const arrayLoanHelpers = `
func set(x,y *int){*x=12;*y=30}
func head(p *[4]int)int{return p[0]}
func change(i *int){*i=0}
func advance(i *int){*i=2}
`

func TestArrayLoan(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"halves", "p:=new([4]int);q:=p;p[i&1]=12;q[2+(i&1)]=30;return p[i&1]+p[2+(i&1)]"},
		{"named", "p:=new([4]int);x,y:=i&1,2+(i&1);a,b:=p,p;a[x]=12;b[y]=30;return p[x]+p[y]"},
		{"copied index", "p:=new([4]int);x:=i&1;y:=2+(i&1);k:=y;q:=p;p[x]=12;r:=q;r[k]=30;return p[x]+p[y]"},
		{"large", "p:=new([2048]int);x:=i&1023;y:=1024+(i&1023);a,b:=p,p;a[x]=12;b[y]=30;return p[x]+p[y]"},
		{"high byte", "p:=new([512]int);x:=uint8(i);y:=256+(i&255);q:=p;p[x]=12;q[y]=30;return p[x]+p[y]"},
		{"explicit deref", "p:=new([4]int);q:=p;(*p)[i&1]=21;(*q)[3]=(*p)[i&1];return p[i&1]+p[3]"},
		{"address", "p:=new([4]int);a:=&p[i&1];b:=&p[2+(i&1)];*a=12;*b=30;return p[i&1]+p[2+(i&1)]"},
		{"copy of address", "p:=new([4]int);x:=i&1;q:=&p[x];r:=q;p[3]=12;*r=30;return p[3]+p[x]"},
		{"address after store", "p:=new([4]int);q:=p;p[i&1]=12;r:=&q[2+(i&1)];*r=30;return p[i&1]+p[2+(i&1)]"},
		{"sibling addresses", "p:=new([4]int);x:=i&1;y:=2+(i&1);q,r:=p,p;a:=&q[x];b:=&r[y];*a=12;*b=30;return p[x]+p[y]"},
		{"arguments", "p:=new([4]int);x:=i&1;y:=2+(i&1);set(&p[x],&p[y]);return p[x]+p[y]"},
		{"saved operand", "p:=new([4]int);q:=p;p[0]=13;q[2+(p[0]&1)]=29;return p[0]+p[3]"},
		{"updated operand", "p:=new([4]int);a,b:=p,p;a[0]++;b[2+(a[0]&1)]++;return p[0]+p[3]+40"},
		{"shift", "p:=new([4]int);a,b:=p,p;a[(i&7)>>2]=12;b[2+((i&7)>>2)]=30;return p[(i&7)>>2]+p[2+((i&7)>>2)]"},
		{"loop", "p:=new([4]int);q:=p;for range 2{p[i&1]+=6;q[2+(i&1)]+=15;i++};return p[0]+p[1]+p[2]+p[3]"},
		{"range halves", "p:=new([4]int);q:=p;for j:=range 2{p[j]+=6;q[j+2]+=15};return p[0]+p[1]+p[2]+p[3]"},
		{"range copies", "p:=new([4]int);for j:=range 2{a,b:=p,p;a[j]=12;b[2+j]=30};return p[0]+p[3]"},
		{"range shift", "p:=new([4]int);q:=p;for j:=range 4{p[j>>1]+=6;q[2+(j>>1)]+=15};return p[1]+p[2]"},
		{"range reversed", "p:=new([4]int);q:=p;for j:=range 2{p[j]=12;q[3-j]=30};return p[1]+p[2]"},
		{"range addresses", "p:=new([4]int);for j:=range uint8(2){a,b:=&p[j],&p[3-j];*a=12;*b=30};return p[1]+p[3]"},
		{"range named", "p:=new([4]int);q:=p;size:=2;for j:=range size{l,h:=j,j+2;p[l]=12;q[h]=30};return p[1]+p[2]"},
		{"range array", "p:=new([4]int);q:=p;for j:=range [2]int{}{p[j]=12;q[3-j]=30};return p[0]+p[2]"},
		{"range last byte", "p:=new([256]int);q:=p;for j:=range uint8(2){p[j]=12;q[254+j]=30};return p[1]+p[255]"},
		{"range last signed", "p:=new([128]int);q:=p;for j:=range int8(2){p[j]=12;q[126+j]=30};return p[1]+p[127]"},
		{"range call", "p:=new([4]int);for j:=range 2{set(&p[j],&p[3-j])};return p[1]+p[3]"},
		{"range backedge", "p:=new([4]int);q:=p;for j:=range 2{p[j]=12;if j==0{continue};q[2+j]=30};return p[0]+p[3]"},
		{"nested range", "p:=new([4]int);q:=p;for j:=range 2{for k:=range 2{p[j]+=3;q[2+k]+=18}};return p[0]+p[3]"},
		{"range operand", "p:=new([4]int);q:=p;for j:=range 2{p[j]=12;q[2+j]=p[j]+18};return p[1]+p[3]"},
		{"offset", "p:=new(struct{pad int;a [4]int});q:=&p.a;p.a[i&1]=12;q[2+(i&1)]=30;return p.a[i&1]+p.a[2+(i&1)]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+arrayLoanHelpers+"func run(i int)int{"+tc.body+"}\nfunc main(){println(run(0),run(1),run(-1),run(2047))}")
			checkProfiles(t, dir, "42 42 42 42\n")
		})
	}
}

func TestArrayLoanReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"one shared cell", "p:=new([4]int);q:=p;p[i&1]++;q[1+(i&1)]++;println(p[0])"},
		{"later read", "p:=new([4]int);q:=p;p[i&1]++;q[2+(i&1)]++;println(q[i&1],p[0])"},
		{"nested operand", "p:=new([4]int);q:=p;p[0]=1;q[2+(q[0]&1)]++;println(p[0])"},
		{"nested call", "p:=new([4]int);q:=p;p[0]=1;q[2+(head(q)&1)]++;println(p[0])"},
		{"sibling operand", "p:=new([4]int);a,b:=p,p;a[i&1]++;b[2+(b[0]&1)]++;println(p[0])"},
		{"reassigned", "p:=new([4]int);x:=2+(i&1);q:=p;p[i&1]++;x=i&1;q[x]++;println(p[0])"},
		{"conditional reassignment", "p:=new([4]int);x:=2+(i&1);q:=p;p[0]++;if i==0{x=0};q[x]++;println(p[0])"},
		{"address taken", "p:=new([4]int);x:=2+(i&1);q:=p;p[0]++;change(&x);q[x]++;println(p[0])"},
		{"captured", "p:=new([4]int);x:=2+(i&1);q:=p;p[0]++;f:=func(){x=0};f();q[x]++;println(p[0])"},
		{"unsigned wrap", "p:=new([256]int);x:=uint8(i)&1+255;q:=p;p[0]++;q[x]++;println(p[0])"},
		{"signed wrap", "p:=new([128]int);x:=int8(i)&1+127;q:=p;p[0]++;q[x]++;println(p[0])"},
		{"truncation", "p:=new([256]int);x:=uint8(256+(i&1));q:=p;p[0]++;q[x]++;println(p[0])"},
		{"parallel overlap", "p:=new([4]int);a,b:=&p[i&1],&p[1+(i&1)];*a=12;*b=30;println(p[1])"},
		{"parallel transfer", "p:=new([4]int);a,b:=&p[i&1],&p[2+(i&1)];ch:=make(chan *[4]int,1);ch<-p;*a=12;*b=30;println((<-ch)[0])"},
		{"parallel unbounded", "p:=new([4]int);a,b:=&p[i],&p[3];*a=12;*b=30;println(p[3])"},
		{"address overlap", "p:=new([4]int);a:=&p[i&1];p[1]++;*a=2;println(p[1])"},
		{"arguments overlap", "p:=new([4]int);x:=i&1;y:=1+(i&1);set(&p[x],&p[y]);println(p[1])"},
		{"large overlap", "p:=new([2048]int);x:=i&1023;y:=1023+(i&1023);a,b:=p,p;a[x]++;b[y]++;println(p[0])"},
		{"offset overlap", "p:=new(struct{pad int;a [4]int});q:=&p.a;p.a[i&1]=12;q[1]=30;println(p.a[1])"},
		{"range shift overlap", "p:=new([4]int);q:=p;for j:=range 5{p[j>>1]++;q[2]++};println(p[0])"},
		{"range overlap", "p:=new([4]int);q:=p;for j:=range 3{p[j]++;q[2]++};println(p[0])"},
		{"range reversed overlap", "p:=new([4]int);q:=p;for j:=range 2{p[j]++;q[2-j]++};println(p[0])"},
		{"range unsigned wrap", "p:=new([256]int);q:=p;for j:=range uint8(2){p[0]++;q[j+255]++};println(p[0])"},
		{"range underflow", "p:=new([256]int);q:=p;for j:=range uint8(2){p[255]++;q[0-j]++};println(p[0])"},
		{"range signed wrap", "p:=new([128]int);q:=p;for j:=range int8(2){p[0]++;q[j+127]++};println(p[0])"},
		{"range changed", "p:=new([4]int);q:=p;for j:=range 2{if i==0{j++};p[j]++;q[2]++};println(p[0])"},
		{"range address taken", "p:=new([4]int);q:=p;for j:=range 2{advance(&j);p[j]++;q[2]++};println(p[0])"},
		{"range captured", "p:=new([4]int);q:=p;for j:=range 2{f:=func(){j=2};f();p[j]++;q[2]++};println(p[0])"},
		{"range reuse", "p:=new([4]int);q:=p;for j:=range 2{for j=range 3{};p[j]++;q[2]++};println(p[0])"},
		{"range count changed", "p:=new([4]int);q:=p;n:=2;if i==0{n++};for j:=range n{p[j]++;q[2]++};println(p[0])"},
		{"range changed copy", "p:=new([4]int);q:=p;for j:=range 2{x:=2+j;if i==0{x=0};p[j]++;q[x]++};println(p[0])"},
		{"range hidden read", "p:=new([4]int);q:=p;for j:=range 2{p[j]++;q[j+2]+=q[j]};println(p[0])"},
		{"range transfer", "p:=new([4]int);ch:=make(chan *[4]int,1);for j:=range 2{a,b:=&p[j],&p[2+j];ch<-p;*a=12;*b=30;println((<-ch)[0])}"},
		{"transfer", "p:=new([4]int);a:=&p[i&1];ch:=make(chan *[4]int,1);ch<-p;*a=30;println((<-ch)[0])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+arrayLoanHelpers+"func run(i int){"+tc.body+"}\nfunc main(){run(0);run(1)}")
			rejectProfiles(t, dir)
		})
	}
}
