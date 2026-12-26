// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const cellProgram = `package main
import "example.org/check/leaf"

type pair struct{a,b int}
type row struct{ pad byte; v pair; tail int }
type table struct{ pad int; rows [2]row }
func addByte(a,b *byte)int{*a+=*b;return int(*a)}
func sum(a,b *int)int{return leaf.Sum(a,b)}
func update[T ~int](a,b *T)int{*a+=*b;return int(*a)}
func both(a *pair,b *int)int{a.a+=*b;return a.a}
func three(a,b,c *int)int{*a+=*b+*c;return *a}
func run(n,m int)int{
	i,j:=n&1,m&1
	_,_=i,j
	var x [2]pair
	_=x
`

func TestStackCells(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"last half", "var y [128]byte;k:=n&63;l:=64+(m&63);p:=&y[k];q:=&y[l];*p=40;*q=2;return addByte(p,q)"},
		{"copied array pointer", "var y [4]int;k:=2+(m&1);p:=&y;q:=p;r:=&q[i];*r=40;p[k]=2;return leaf.Update(r,&p[k])"},
		{"separate halves", "var y [4]int;k:=2+(m&1);y[i]=40;y[k]=2;return leaf.Update(&y[i],&y[k])"},
		{"separate copies", "var y [4]int;k:=(m&1)+2;a:=&y[i];b:=&y[k];p:=a;q:=b;*p=40;*q=2;return leaf.Update(p,q)"},
		{"separate rows", "var y [4]row;k:=2+(m&1);p:=&y[i];q:=&y[k];p.tail=40;q.tail=2;return update(&p.tail,&q.tail)"},
		{"fixed outside", "var y [4]int;y[i]=40;y[2]=2;return leaf.Update(&y[i],&y[2])"},
		{"unsigned halves", "var y [4]int;a:=uint8(n)&1;b:=uint8(m)&1+2;y[a]=40;y[b]=2;return update(&y[a],&y[b])"},
		{"direct", "x[i].a=40;x[j].b=2;return leaf.Update(&x[i].a,&x[j].b)"},
		{"saved", "a:=&x[i].a;b:=&x[j].b;*a=40;*b=2;return leaf.Update(a,b)"},
		{"copied", "p:=&x[i];q:=&x[j];a:=&p.a;b:=&q.b;r:=a;s:=b;*r=40;*s=2;return leaf.Update(r,s)"},
		{"deferred generic", "p:=&x[i];p.a=42;defer update(&p.a,&p.b);return p.a"},
		{"deferred loop", "p:=&x[i];p.b=42;for range 2{defer leaf.Read(&p.b)};return p.b"},
		{"deferred field", "p:=&x[i];p.b=42;defer leaf.Read(&p.b);return p.b"},
		{"branch partition", "var y [8]int;k:=2*i;if m<0{k+=4};a,b:=&y[k],&y[k+1];*a=40;*b=2;return leaf.Update(a,b)"},
		{"changed index", "var y [8]int;k:=2*i;if m<0{k+=4};a:=&y[k];k++;b:=&y[k];*a=40;*b=2;return leaf.Update(a,b)"},
		{"same row", "p:=&x[i];p.a=40;p.b=2;return leaf.Update(&p.a,&p.b)"},
		{"sibling", "p:=&x[i];a:=&p.a;*a=40;p.b=2;return leaf.Update(a,&p.b)"},
		{"fixed", "a:=&x[i].a;*a=40;x[1].b=2;return leaf.Update(a,&x[1].b)"},
		{"generic", "a:=&x[i].a;b:=&x[j].b;*a=40;*b=2;return update(a,b)"},
		{"named", "type ref *int;p:=&x[i].a;var a ref=p;b:=&x[j].b;*a=40;*b=2;return leaf.Update(a,b)"},
		{"reassigned", "p:=&x[i];i=1-i;q:=&x[i];a:=&p.a;b:=&q.b;*a=40;*b=2;leaf.Update(a,b);return x[n&1].a"},
		{"matrix", "var y [2][2]int;a:=&y[i][0];b:=&y[j][1];*a=40;*b=2;return leaf.Update(a,b)"},
		{"row pointers", "var y [2][2]int;p:=&y[i];q:=&y[j];p[0]=40;q[1]=2;return leaf.Update(&p[0],&q[1])"},
		{"nested", "var y table;a:=&y.rows[i].v.a;b:=&y.rows[j].v.b;*a=40;*b=2;return leaf.Update(a,b)"},
		{"array pointer", "p:=&x;a:=&p[i].a;b:=&p[j].b;*a=40;*b=2;return leaf.Update(a,b)"},
		{"nested copies", "var y table;p:=&y.rows[i];q:=&p.v;r:=q;a:=&r.a;b:=&y.rows[j].v.b;*a=40;*b=2;return leaf.Update(a,b)"},
		{"three arguments", "var y [2]row;a:=&y[i].v.a;b:=&y[j].v.b;c:=&y[i].tail;*a=30;*b=7;*c=5;return three(a,b,c)"},
		{"last byte", "var y [2][64]byte;a:=&y[i][63];b:=&y[j][62];*a=40;*b=2;return addByte(a,b)"},
		{"shared", "a:=&x[i].a;b:=&x[j].a;x[0].a=21;x[1].a=21;return sum(a,b)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", scalarAccess)
			write(t, dir, "main.go", cellProgram+tc.body+`
}
func main(){if run(0,0)==42&&run(0,1)==42&&run(-1,0)==42&&run(1,1)==42{println("ok")}}
`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestDeferredStackProjection(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", scalarAccess)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"

type pair struct{ a, b int }
type record struct{ cells [2]pair }
type ref *int

func report(p *int, before int){ println(before, *p) }

func run(n int, active bool) {
	i:=n&1
	var x record
	x.cells[i]=pair{3,4}
	p:=&x
	row:=&p.cells[i]
	q:=row
	var saved ref=&q.a
	defer report((*int)(saved), *saved)
	defer report(&q.b, q.b)
	if active {
		defer leaf.Update(&p.cells[i].a, &row.b)
	}
	i=1-i
	x.cells[i]=pair{50,60}
	q.a=10
	q.b=2
}

func main(){
	run(0,false)
	run(1,true)
}`)
	checkProfiles(t, dir, "4 2\n3 10\n4 2\n3 12\n")
}

func TestStackCellsReject(t *testing.T) {
	const overlap = "overlapping exclusive borrows in call"
	const bound = "local pointer borrow requires a stable field or array element"
	for _, tc := range []struct{ name, body, want string }{
		{"last half overlap", "var y [128]byte;k:=n&63;l:=63+(m&63);p:=&y[k];q:=&y[l];return addByte(p,q)", overlap},
		{"range overwrite", "var y [4]int;k:=2+(m&1);for i=range 4{};return leaf.Update(&y[i],&y[k])", overlap},
		{"initializer overwrite", "var y [4]int;k:=2+(m&1);if i=2;n==0{return 0};return leaf.Update(&y[i],&y[k])", overlap},
		{"tuple overwrite", "var y [4]int;k:=2+(m&1);_,i=0,k;return leaf.Update(&y[i],&y[k])", overlap},
		{"closure overwrite", "var y [4]int;k:=2+(m&1);func(){i=2}();return leaf.Update(&y[i],&y[k])", overlap},
		{"shared endpoint", "var y [4]int;k:=1+(m&1);return leaf.Update(&y[i],&y[k])", overlap},
		{"later assignment", "var y [4]int;k:=2+(m&1);i=2;return leaf.Update(&y[i],&y[k])", overlap},
		{"conditional assignment", "var y [4]int;k:=2+(m&1);if m==0{k=1};return leaf.Update(&y[i],&y[k])", overlap},
		{"swapped index", "var y [4]int;k:=2+(m&1);i,k=k,i;return leaf.Update(&y[i],&y[2])", overlap},
		{"copied after update", "var y [4]int;k:=2+(m&1);i=k;a:=&y[i];q:=a;return leaf.Update(q,&y[k])", overlap},
		{"same field", "return leaf.Update(&x[i].a,&x[j].a)", overlap},
		{"fixed overlap", "a:=&x[i].b;return leaf.Update(&x[1].b,a)", overlap},
		{"whole record", "p:=&x[i];a:=&x[j].b;return both(p,a)", overlap},
		{"whole fixed record", "p:=&x[0];return both(p,&x[i].b)", overlap},
		{"branch overlap", "var y [8]int;k:=2*i;if m<0{k+=3};a,b:=&y[k],&y[3];return leaf.Update(a,b)", overlap},
		{"unchanged on one path", "var y [8]int;k:=2*i;a:=&y[k];if m<0{k++};b:=&y[k];return leaf.Update(a,b)", overlap},
		{"same row", "p:=&x[i];q:=p;return leaf.Update(&p.a,&q.a)", overlap},
		{"saved overlap", "p:=&x[i];q:=&p.a;r:=q;return leaf.Update(r,&x[j].a)", overlap},
		{"named", "type ref *int;p:=&x[i].a;var q ref=p;return leaf.Update(q,&x[j].a)", overlap},
		{"reassigned", "p:=&x[i];i=j;q:=&x[i];return leaf.Update(&p.b,&q.b)", overlap},
		{"nested", "var y table;p:=&y.rows[i];q:=&p.v;r:=q;a:=&r.b;return leaf.Update(a,&y.rows[j].v.b)", overlap},
		{"matrix", "var y [2][2]int;a:=&y[i][0];b:=&y[0][j];return leaf.Update(a,b)", overlap},
		{"third overlaps", "var y [2]row;a:=&y[i].v.a;b:=&y[j].v.b;c:=&y[1].v.a;return three(a,b,c)", overlap},
		{"unknown row", "k:=n;a:=&x[k].a;return leaf.Read(a)", bound},
		{"possible overflow", "if m<0{i=2};a:=&x[i].a;return leaf.Read(a)", bound},
		{"capture", "p:=&x[i].a;f:=func()int{return *p};return f()", "cannot be captured"},
		{"defer", "p:=&x[i];defer leaf.Update(&p.b,&x[j].b);return 0", overlap},
		{"deferred generic", "p:=&x[i];defer update(&p.a,&x[j].a);return 0", overlap},
		{"deferred copy", "p:=&x[i];q:=p;defer leaf.Update(&p.b,&q.b);return 0", overlap},
		{"deferred conversion", "type ref *int;var p ref=&x[i].b;defer leaf.Update((*int)(p),&x[j].b);return 0", overlap},
		{"converted deferred index", "type ref *int;p:=&x;defer leaf.Read((*int)(ref(&p[n].a)));return 0", "deferred stack borrow requires a proven array index"},
		{"direct deferred index", "defer leaf.Read(&x[n].a);return 0", "deferred stack borrow requires a proven array index"},
		{"nested deferred index", "var y [2][2]int;defer leaf.Read(&y[i][m+1]);return 0", "deferred stack borrow requires a proven array index"},
		{"deferred index", "var y table;p:=&y;k:=n+2;defer leaf.Read(&p.rows[k].tail);return 0", "deferred stack borrow requires a proven array index"},
		{"deferred loop", "p:=&x[i];for range 2{defer leaf.Update(&p.b,&x[j].b)};return 0", overlap},
		{"goroutine", "p:=&x[i];go leaf.Read(&p.b);return 0", "goroutines are unsupported outside direct worker spawns"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", scalarAccess)
			write(t, dir, "main.go", cellProgram+tc.body+`
}
func main(){println(run(0,0))}
`)
			rejectProfilesWith(t, dir, tc.want)
		})
	}
}

// The local layout is independent of the shape used for the input.
// The two pointers must pick adjacent cells even after k changes.
func TestStackCellsGeneric(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Histogram[T ~byte](p []T) (int,int) {
 var bins [8]int
 for _,v:=range p {
  k:=int(v&1)*2
  if v&2!=0{k+=4}
  symbols,size:=&bins[k],&bins[k+1]
  k=0
  *symbols++
  *size+=int(v&3)+1
 }
 return bins[0]+bins[2]+bins[4]+bins[6],bins[1]+bins[3]+bins[5]+bins[7]
}
func Pick[T ~int](n T) int {
 var a,b int
 p:=&a
 if n>0 {p=&b}
 *p=42
 return a-b
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type Symbol byte
type Count int
func main(){
 var p [256]Symbol
 for i:=range p {p[i]=Symbol(i)}
 n,size:=leaf.Histogram(p[:])
 println(n,size,leaf.Pick(Count(1)),leaf.Pick(-1))
}`)
	checkProfiles(t, dir, "256 640 -42 42\n")
}
