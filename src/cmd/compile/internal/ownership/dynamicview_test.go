// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

const viewWindows = `package leaf

func Buffer() []int { return make([]int, 4, 4096) }
func Window(s []int, lo, hi int) []int {
	if lo >= 0 && lo <= hi && hi <= len(s) {
		return s[lo:hi]
	}
	return nil
}
func Tail(s []int, i int) []int {
	if i >= 0 && i <= len(s) { return s[i:] }
	return s
}
func Guard(s []int) []int { if len(s) > 1 { return s[:2:2] }; return nil }
func Head(s []int) []int { return s[:1:1] }
func Pair(a, b []int) { if len(a)>0 && len(b)>0 { a[0]=1; b[0]=2 } }
`

func TestDynamicView(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", viewWindows)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"

func part(s []int,i int) []int {
	if 0<=i && i<=len(s) {return s[:i]}
	return nil
}
func main(){
	s:=leaf.Buffer()
	s[1]=7
	v:=leaf.Window(s,1,3)
	if len(v)!=2 || cap(v)!=4095 || v[0]!=7 {return}
	v[0]=8
	w:=leaf.Tail(v,1)
	if len(w)!=1 || w[0]!=0 {return}
	w[0]=9
	u:=part(s,3)
	if len(u)!=3 || u[1]!=8 || u[2]!=9 {return}
	g:=leaf.Guard(s)
	if len(g)!=2 || cap(g)!=2 {return}
	bad:=leaf.Window(s,-1,1)
	if bad!=nil {return}
	end:=leaf.Window(s,4,4)
	if end==nil || len(end)!=0 || cap(end)!=4092 {return}
	s=append(s,10)
	if s[4]==10 {println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestTrimAffix(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bytes"
func main(){
	s:=make([]byte,4,8)
	s[0]='a';s[1]='b';s[2]='b';s[3]='a'
	p:=make([]byte,1)
	p[0]='a'
	pre:=bytes.TrimPrefix(s,p)
	post:=bytes.TrimSuffix(pre,p)
	if len(pre)!=3 || cap(pre)!=7 || len(post)!=2 || cap(post)!=7 {return}
	if post[0]!='b' || post[1]!='b' {return}
	post[1]='c'
	if s[2]!='c' {return}
	miss:=bytes.TrimSuffix(post,p)
	if len(miss)!=2 || cap(miss)!=7 {return}
	long:=bytes.TrimPrefix(p,s)
	if len(long)!=1 || cap(long)!=1 {return}
	var z []byte
	n:=bytes.TrimSuffix(z,z)
	if n!=nil{return}
	t:=bytes.TrimPrefix(s,z)
	if len(t)!=4{return}
	println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestDynamicViewReject(t *testing.T) {
	for _, tc := range []struct{ name, decl, body, want string }{
		{"write through source", "func f(s []int) []int {if len(s)>0{s[0]=1};return s}", "v:=f(s);leaf.Pair(s,v)", "overlapping exclusive"},
		{"forwarded write", "func set(s []int) {if len(s)>0{s[0]=1}};func f(s []int) []int {set(s);return s}", "v:=f(s);leaf.Pair(s,v)", "overlapping exclusive"},
		{"forward second", "func f(s,t []int) []int {return leaf.Tail(t,0)}", "", "cannot return a slice borrow"},
		{"forward stack", "func f(s []int) []int {t:=make([]int,1);return leaf.Tail(t,0)}", "", "cannot return a slice borrow"},
		{"forward cycle", "func f(s []int) []int {return g(s)};func g(s []int) []int {return f(s)}", "", "cannot return a slice borrow"},
		{"forward bounds", "func f(s []int) []int {return leaf.Head(s)}", "", "cannot prove bounds"},
		{"forward growth", "func f(s []int) []int {return leaf.Tail(s,1)}", "for range 2{v:=f(s);s=append(s,3);read(v)}", "ownership:"},
		{"write through view", "func f(s []int) []int {v:=leaf.Tail(s,0);if len(v)>0{v[0]=3};return s}", "v:=f(s);leaf.Pair(s,v)", "overlapping exclusive"},
		{"unguarded", "func f(s []int, i int) []int {return s[i:]}", "", "cannot return a slice borrow"},
		{"negative", "func f(s []int, i int) []int {if i<=len(s){return s[i:]};return nil}", "", "cannot return a slice borrow"},
		{"reversed", "func f(s []int, i,j int) []int {if i>=0 && j>=0 && i<=len(s) && j<=len(s){return s[i:j]};return s}", "", "cannot return a slice borrow"},
		{"another slice", "func f(s,t []int) []int {if len(t)>0{return t[:0]};return s}", "", "cannot return a slice borrow"},
		{"reassigned", "func f(s,t []int) []int {s=t;return s}", "", "cannot return a slice borrow"},
		{"fresh", "func f(s []int) []int {if len(s)==0{return make([]int,1)};return s}", "", "cannot return a slice borrow"},
		{"stack", "func f(s []int) []int {var a [2]int;return a[:]}", "", "cannot return a slice borrow"},
		{"length", "", "v:=leaf.Window(s,0,2);w:=leaf.Head(v);read(w)", "cannot prove bounds"},
		{"grow", "", "for range 2{v:=leaf.Window(s,0,2);s=append(s,3);read(v)}", "ownership:"},
		{"grow in loop", "", "for range 2{v:=leaf.Tail(s,1);for range 2 {read(v);s=append(s,1)}}", "ownership:"},
		{"replace", "", "v:=leaf.Window(s,0,2);v=append(v,3);read(v)", "ownership:"},
		{"exclusive", "", "v:=leaf.Window(s,1,3);leaf.Pair(s,v)", "overlapping exclusive"},
		{"nested", "", "v:=leaf.Tail(s,1);w:=v[:];leaf.Pair(w,s)", "overlapping exclusive"},
		{"deferred", "", "defer leaf.Tail(s,1)", "defining local"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", viewWindows)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func read([]int){}
`+tc.decl+`
func main(){s:=leaf.Buffer();read(s);`+tc.body+`}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected %q: %v %s", tc.want, err, out)
			}
		})
	}
}

// Compare nilness and capacity as well as length and byte contents.
// A byte view and a string view differ on fully trimmed inputs.
func TestByteTrimViews(t *testing.T) {
	const cut = " \x00�\u0085\u00a0\u3000🕓"
	var want uint64
	for i := range 1 << 16 {
		s := make([]byte, 2, 5)
		s[0] = byte(i)
		s[1] = byte(i >> 8)
		for _, v := range [][]byte{bytes.TrimLeft(s, cut), bytes.TrimRight(s, cut), bytes.Trim(s, cut), bytes.TrimSpace(s)} {
			want = want*17 + uint64(len(v))*8 + uint64(cap(v))
			if v == nil {
				want++
			}
			for _, b := range v {
				want = want*257 + uint64(b)
			}
		}
	}
	dir := setup(t)
	write(t, dir, "main.go", fmt.Sprintf(`package main
import "bytes"

func hash(h uint64, v []byte) uint64 {
	h=h*17+uint64(len(v))*8+uint64(cap(v))
	if v==nil{h++}
	for _,b:=range v{h=h*257+uint64(b)}
	return h
}
func main() {
	const cut=%q
	s:=make([]byte,2,5)
	var h uint64
	for i:=range 1<<16 {
		s[0]=byte(i);s[1]=byte(i>>8)
		l:=bytes.TrimLeft(s,cut)
		r:=bytes.TrimRight(s,cut)
		m:=bytes.Trim(s,cut)
		z:=bytes.TrimSpace(s)
		h=hash(h,l)
		h=hash(h,r)
		h=hash(h,m)
		h=hash(h,z)
	}
	if h!=%d{return}
	a:=make([]byte,0,3)
	l:=bytes.TrimLeft(a,"")
	r:=bytes.TrimRight(a,"")
	b:=bytes.Trim(a,"")
	z:=bytes.TrimSpace(a)
	if l!=nil||r==nil||cap(r)!=3||b!=nil||z!=nil{return}
	q:=[]byte{0xe3,0x80,0x80,'x',0xf0,0x9f,0x95,0x93}
	v:=bytes.Trim(q,cut)
	if len(v)!=1||v[0]!='x'||cap(v)!=5{return}
	v[0]='y'
	if q[3]=='y'{println("pass")}
}`, cut, want))
	checkProfiles(t, dir, "pass\n")
}

func TestForwardView(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", viewWindows)
	write(t, dir, "middle/middle.go", `package middle
import (
 "bytes"
 "example.org/check/leaf"
)
func Drop(s []int,n int) []int { return drop(s,n) }
func drop(s []int,n int) []int { return leaf.Tail(s,n) }
func First(s []int) []int { if len(s)>0 {return leaf.Head(s)};return nil }
func Unquote(s []byte) []byte { return bytes.TrimPrefix(s,[]byte{'"'}) }
func Strip(s []byte) []byte { return bytes.TrimSpace(s) }
`)
	write(t, dir, "main.go", `package main
import (
 "example.org/check/leaf"
 "example.org/check/middle"
)
func main(){
 s:=leaf.Buffer()
 s[2]=5
 v:=middle.Drop(s,2)
 w:=middle.First(v)
 if len(w)!=1||cap(w)!=1||w[0]!=5{return}
 w[0]=6
 if s[2]!=6{return}
 b:=[]byte{' ','"','a',' '}
 t:=middle.Strip(b)
 r:=middle.Unquote(t)
 if len(r)!=1||r[0]!='a'{return}
 r[0]='b'
 if b[2]=='b'{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestViewInMixedFrame(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", viewWindows)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func combine(s []int) bool {
	a:=leaf.Buffer()
	b:=make([]int,3)
	c:=[]int{1,2,3}
	p:=leaf.Tail(s,1)
	q:=leaf.Tail(a,2)
	r:=leaf.Tail(b,1)
	v:=leaf.Tail(c,1)
	leaf.Pair(p,q)
	leaf.Pair(r,v)
	return a[2]==2 && b[1]==1 && c[1]==2
}
func main() {
	s:=make([]int,4)
	if combine(s) && s[1]==1 {println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}
