// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const arrayLoanHelpers = `
type record struct{ a,b int }
type padded struct{ before byte; inner record; after byte }
func set(x,y *int){*x=12;*y=30}
func head(p *[4]int)int{return p[0]}
func change(i *int){*i=0}
func advance(i *int){*i=2}
`

func TestArrayLoan(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"branch stride", "p:=new([16]int);k:=(i&3)*2;if i<0{k+=8};set(&p[k],&p[k+1]);return p[k]+p[k+1]"},
		{"tuple update", "p:=new([16]int);k,j:=0,8;if i<0{k,j=j,k};a,b:=&p[k],&p[j+1];*a=12;*b=30;return p[k]+p[j+1]"},
		{"mutable stride", "p:=new([16]int);k:=(i&3)*2;if i<0{k+=8};q:=p;p[k]=12;q[k+1]=30;return p[k]+p[k+1]"},
		{"distinct sites", "p:=new([4]int);k:=i&1;a:=&p[k];k+=2;b:=&p[k];*a=12;*b=30;return p[k-2]+p[k]"},
		{"matrix fields", "p:=new([4][4]record);j,k:=i&3,(i>>2)&3;set(&p[j][k].a,&p[k][j].b);return p[j][k].a+p[k][j].b"},
		{"matrix parity", "p:=new([4][8]int);j,k:=i&3,(i>>2)&3;set(&p[j][2*k],&p[k][2*j+1]);return p[j][2*k]+p[k][2*j+1]"},
		{"matrix columns", "p:=new([4][4]int);j,k:=i&3,(i>>2)&3;set(&p[j][1],&p[k][2]);return p[j][1]+p[k][2]"},
		{"matrix nested", "p:=new([4][4][4]padded);j,k:=i&3,(i>>2)&3;set(&p[j][k][j].inner.a,&p[k][j][k].inner.b);return p[j][k][j].inner.a+p[k][j][k].inner.b"},
		{"even odd", "p:=new([8]int);q:=p;j,k:=i&3,(i>>2)&3;p[j*2]=12;q[k*2+1]=30;return p[j*2]+p[k*2+1]"},
		{"mask stride", "p:=new([8]int);x,y:=i&6,(i>>1)&6+1;left,right:=&p[x],&p[y];*left=12;*right=30;return p[x]+p[y]"},
		{"unequal strides", "p:=new([16]int);j,k:=i&3,(i>>2)&3;x,y:=4*j,1+(k<<1);set(&p[x],&p[y]);return p[x]+p[y]"},
		{"reverse stride", "p:=new([16]int);j,k:=i&3,(i>>2)&3;x,y:=3*j,10-3*k;set(&p[x],&p[y]);return p[x]+p[y]"},
		{"constant in gap", "p:=new([16]int);j:=i&3;set(&p[3],&p[2*j]);return p[3]+p[2*j]"},
		{"stack stride", "var p [8]int;x,y:=(i&3)*2,(i&3)*2+1;set(&p[x],&p[y]);return p[x]+p[y]"},
		{"pointer fields", "p:=new([4]record);j,k:=i&3,(i>>2)&3;q:=p;p[j].a=12;q[k].b=30;return p[j].a+p[k].b"},
		{"record addresses", "p:=new([4]record);j,k:=i&3,(i>>2)&3;left,right:=&p[j].a,&p[k].b;*left=12;*right=30;return p[j].a+p[k].b"},
		{"nested padded fields", "p:=new([4]padded);j,k:=i&3,(i>>2)&3;set(&p[j].inner.a,&p[k].inner.b);return p[j].inner.a+p[k].inner.b"},
		{"projected copies", "p:=new([4]record);q,r:=p,p;j,k:=i&3,(i>>2)&3;a:=&q[j].a;b:=&r[k].b;*a=12;*b=30;return p[j].a+p[k].b"},
		{"strided fields", "p:=new([8]record);j,k:=i&3,(i>>2)&3;set(&p[j*2].a,&p[2*k+1].a);return p[j*2].a+p[2*k+1].a"},
		{"loop stride", "p:=new([8]int);q:=p;for j:=range 4{p[2*j]=12;q[2*j+1]=30};return p[6]+p[7]"},
		{"stride in field", "p:=new(struct{pad int;v [8]int});q:=&p.v;j:=i&3;p.v[2*j]=12;q[2*j+1]=30;return p.v[2*j]+p.v[2*j+1]"},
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
		{"variable trip count", "p:=new([8]int);q:=p;count:=(i&3)+1;for j:=range count{p[j]=12;q[4+j]=30};return p[0]+p[4]"},
		{"variable range addresses", "p:=new([8]int);for j:=range (i&3)+1{a,b:=&p[j],&p[7-j];*a=12;*b=30};return p[0]+p[7]"},
		{"variable range zero", "p:=new([8]int);q:=p;n:=i&3;for j:=range n{p[j]=12;q[4+j]=30};if n==0{return 42};return p[0]+p[4]"},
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
		{"named mask", "p:=new([8]int);mask:=3;j:=i&mask;q:=p;p[j]=12;q[4+j]=30;return p[j]+p[j+4]"},
		{"quotient", "p:=new([8]int);j:=(i&15)/4;q:=p;p[j]=12;q[j+4]=30;return p[j]+p[j+4]"},
		{"saved mask", "p:=new([8]int);j:=i&3;q:=p;p[j]=12;q[j+4]=30;return p[j]+p[j+4]"},
		{"saved offset first", "p:=new([8]int);j:=i&3;k:=j+4;q:=p;p[k]=12;q[j]=30;return p[j]+p[k]"},
		{"never indexed directly", "p:=new([16]int);j:=i&3;k:=j+4;a,b:=&p[k],&p[8+k];*a=12;*b=30;return p[k]+p[k+8]"},
		{"independent offsets", "p:=new([16]int);a,b:=i&1,(i>>2)&1;x,y:=a+b,8+2*a+b;set(&p[x],&p[y]);return p[x]+p[y]"},
		{"left shift", "p:=new([16]int);j:=i&3;k:=j<<1;q:=p;p[k]=12;q[k+8]=30;return p[k]+p[k+8]"},
		{"right shift lower bound", "p:=new([8]int);j:=8+(i&7);k:=j>>1;q:=p;p[3]=12;q[k]=30;return p[3]+p[k]"},
		{"index difference", "p:=new([16]int);x,y:=12+(i&3),i&3;j:=x-y;q:=p;p[y]=12;q[j]=30;return p[y]+p[j]"},
		{"unsigned modulo", "p:=new([8]int);j:=uint8(i)%4;left,right:=&p[j],&p[7-j];*left=12;*right=30;return p[j]+p[7-j]"},
		{"widening", "p:=new([8]int);j:=int8(i&3);k:=uint64(j)+4;q:=p;p[j]=12;q[k]=30;return p[j]+p[k]"},
		{"nonnegative signed modulo", "p:=new([8]int);k:=i&127;j:=k%4;q:=p;p[j]=12;q[4+j]=30;return p[j]+p[j+4]"},
		{"branch", "p:=new([8]int);q:=p;j:=i&3;if i==0{p[j]=12;q[4+j]=30}else{p[4+j]=12;q[j]=30};return p[j]+p[4+j]"},
		{"loop local", "p:=new([16]int);q:=p;for k:=range 4{j:=2*k;p[j]=12;q[8+j]=30};return p[6]+p[14]"},
		{"stack arguments", "var p [8]int;j:=i&3;k:=4+j;set(&p[j],&p[k]);return p[j]+p[k]"},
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
		{"branch loses stride", "p:=new([16]int);k:=(i&3)*2;if i<0{k+=7};set(&p[k],&p[7])"},
		{"changed after borrow", "p:=new([4]int);k:=i&1;a:=&p[k];if i<0{k+=2};b:=&p[k];*a=12;*b=30;println(p[0])"},
		{"matrix transpose", "p:=new([4][4]record);j,k:=i&3,(i>>2)&3;set(&p[j][k].a,&p[k][j].a)"},
		{"matrix parity conflict", "p:=new([4][8]int);j,k:=i&3,(i>>2)&3;set(&p[j][2*k],&p[k][2*j])"},
		{"matrix fixed conflict", "p:=new([4][4]int);j,k:=i&3,(i>>2)&3;set(&p[j][k],&p[3][2])"},
		{"matrix whole row", "p:=new([4][4]int);j,k:=i&3,(i>>2)&3;a:=&p[j][k];p[1]=[4]int{};*a=12;println(p[1][1])"},
		{"intersecting strides", "p:=new([16]int);j,k:=i&3,(i>>2)&3;set(&p[2*j],&p[3*k+1])"},
		{"stride hits fixed cell", "p:=new([16]int);j:=i&3;set(&p[6],&p[2*j])"},
		{"stride becomes odd", "p:=new([8]int);x:=2*(i&3);if i==0{x=3};set(&p[x],&p[3])"},
		{"stride truncated", "p:=new([256]int);x:=uint8(i&3);set(&p[uint8(255)+x*3],&p[2])"},
		{"reused field", "p:=new([4]record);j,k:=i&3,(i>>2)&3;set(&p[j].a,&p[k].a)"},
		{"shared record cell", "p:=new([8]record);q:=p;j,k:=i&3,(i>>2)&3;p[j*2].a=12;q[2+k*2].a=30;println(p[0].a)"},
		{"copied record cell", "p:=new([4]record);q,r:=p,p;j,k:=i&3,(i>>2)&3;a:=&q[j].a;b:=&r[k].a;*a=12;*b=30;println(p[0].a)"},
		{"whole record", "p:=new([4]record);j:=i&3;a:=&p[j].a;p[2]=record{};*a=12;println(p[0].a)"},
		{"later use of field", "p:=new([4]record);q:=p;j,k:=i&3,(i>>2)&3;p[j].a=12;q[k].b=30;println(q[j].a,p[k].b)"},
		{"hidden field read", "p:=new([4]record);q:=p;j:=i&3;p[j].a=1;q[q[j].a&3].b++;println(p[0].a)"},
		{"address captured by call", "p:=new([4]record);j:=i&3;q:=p;a:=&q[j].a;p[0].a++;set(a,&p[1].b);println(p[0].a)"},
		{"element owner sent", "p:=new([8]int);j:=i&3;a,b:=&p[2*j],&p[2*j+1];c:=make(chan *[8]int,1);c<-p;*a=12;*b=30;println((<-c)[0])"},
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
		{"variable range endpoint", "p:=new([8]int);q:=p;count:=(i&3)+2;for j:=range count{p[j]++;q[4]++};println(p[0])"},
		{"variable range count reassigned", "p:=new([8]int);q:=p;count:=(i&3)+1;if i==0{count=5};for j:=range count{p[j]++;q[4]++};println(p[0])"},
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
		{"mask changes", "p:=new([8]int);mask:=3;if i!=0{mask=7};j:=i&mask;q:=p;p[j]++;q[4]++;println(p[0])"},
		{"quotient overlap", "p:=new([8]int);j:=(i&15)/3;q:=p;p[j]++;q[4]++;println(p[0])"},
		{"saved mask overlap", "p:=new([8]int);j:=i&3;k:=3+j;q:=p;p[j]++;q[k]++;println(p[0])"},
		{"saved operand changes", "p:=new([8]int);j:=i&3;k:=j+4;j=4;q:=p;p[j]++;q[k]++;println(p[0])"},
		{"index source captured", "p:=new([8]int);j:=i&3;f:=func(){j=4};f();q:=p;p[j]++;q[4]++;println(p[0])"},
		{"index tuple changes", "p:=new([8]int);j:=i&3;k:=4+j;j,k=k,j;q:=p;p[j]++;q[4]++;println(p[0])"},
		{"index narrow conversion", "p:=new([256]int);j:=i&3;k:=uint8(255+j);q:=p;p[0]++;q[k]++;println(p[0])"},
		{"index product wraps", "p:=new([256]int);j:=uint8(i)&3;k:=uint8(128)+j;q:=p;p[0]++;q[k*2]++;println(p[0])"},
		{"index shift wraps", "p:=new([256]int);k:=uint8(i)&3+128;q:=p;p[0]++;q[k<<1]++;println(p[0])"},
		{"index subtract wraps", "p:=new([256]int);j:=uint8(i)&3;k:=j-1;q:=p;p[255]++;q[k]++;println(p[0])"},
		{"negative dividend", "p:=new([8]int);k:=i%4+4;q:=p;p[3]++;q[k]++;println(p[0])"},
		{"shared sum endpoint", "p:=new([8]int);j,k:=i&1,(i>>1)&1;q:=p;p[2]++;q[j+k]++;println(p[0])"},
		{"shared product endpoint", "p:=new([16]int);j:=i&3;q:=p;p[j*2]++;q[6+j*2]++;println(p[0])"},
		{"nested offset read", "p:=new([8]int);j:=i&1;q:=p;p[0]=1;q[4+j+(q[0]&1)]++;println(p[0])"},
		{"composed owner move", "p:=new([8]int);j:=i&3;l,h:=&p[j],&p[4+j];c:=make(chan *[8]int,1);c<-p;*l=12;*h=30;println((<-c)[0])"},
		{"transfer", "p:=new([4]int);a:=&p[i&1];ch:=make(chan *[4]int,1);ch<-p;*a=30;println((<-ch)[0])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+arrayLoanHelpers+"func run(i int){"+tc.body+"}\nfunc main(){run(0);run(1)}")
			rejectProfiles(t, dir)
		})
	}
}
