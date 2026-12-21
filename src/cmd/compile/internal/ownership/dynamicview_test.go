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
		{"replaced alias", "func f(s,t []int) []int {v:=s[:];v=t;return v}", "", "cannot return a slice borrow"},
		{"branch aliases", "func f(s,t []int) []int {v:=s[:];w:=t[:];if len(s)>0{return v};return w}", "", "cannot return a slice borrow"},
		{"local projection", "func f(s []int) []int {v:=s[:0];return v}", "w:=f(s);u:=leaf.Head(w);read(u)", "cannot prove bounds"},
		{"local forwarding", "func f(s []int) []int {v:=s[:];return leaf.Tail(v,1)}", "v:=f(s);leaf.Pair(v,s)", "overlapping exclusive"},
		{"write through source", "func f(s []int) []int {if len(s)>0{s[0]=1};return s}", "v:=f(s);leaf.Pair(s,v)", "overlapping exclusive"},
		{"forwarded write", "func set(s []int) {if len(s)>0{s[0]=1}};func f(s []int) []int {set(s);return s}", "v:=f(s);leaf.Pair(s,v)", "overlapping exclusive"},
		{"forward second", "func f(s,t []int) []int {return leaf.Tail(t,0)}", "b:=leaf.Buffer();v:=f(s,b);leaf.Pair(b,v)", "overlapping exclusive"},
		{"forward stack", "func f(s []int) []int {t:=make([]int,1);return leaf.Tail(t,0)}", "", "cannot return a slice borrow"},
		{"forward cycle", "func f(s []int) []int {return g(s)};func g(s []int) []int {return f(s)}", "", "cannot return a slice borrow"},
		{"forward bounds", "func f(s []int) []int {return leaf.Head(s)}", "", "cannot prove bounds"},
		{"write through view", "func f(s []int) []int {v:=leaf.Tail(s,0);if len(v)>0{v[0]=3};return s}", "v:=f(s);leaf.Pair(s,v)", "overlapping exclusive"},
		{"unguarded", "func f(s []int, i int) []int {return s[i:]}", "", "cannot return a slice borrow"},
		{"negative", "func f(s []int, i int) []int {if i<=len(s){return s[i:]};return nil}", "", "cannot return a slice borrow"},
		{"reversed", "func f(s []int, i,j int) []int {if i>=0 && j>=0 && i<=len(s) && j<=len(s){return s[i:j]};return s}", "", "cannot return a slice borrow"},
		{"another slice", "func f(s,t []int) []int {if len(t)>0{return t[:0]};return s}", "", "cannot return a slice borrow"},
		{"reassigned", "func f(s,t []int) []int {s=t;return s}", "", "cannot return a slice borrow"},
		{"fresh", "func f(s []int) []int {if len(s)==0{return make([]int,1)};return s}", "", "cannot return a slice borrow"},
		{"stack", "func f(s []int) []int {var a [2]int;return a[:]}", "", "cannot return a slice borrow"},
		{"length", "", "v:=leaf.Window(s,0,2);w:=leaf.Head(v);read(w)", "cannot prove bounds"},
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

const trimLibrary = `package leaf

//go:noinline
func Crop(s []byte, left bool) []byte {
	if len(s) >= 2 {
		if left { return s[1:] }
		return s[:len(s)-2]
	}
	return s
}

//go:noinline
func Middle(s []byte) []byte {
	if len(s) >= 3 { return s[1:len(s)-2:len(s)-1] }
	return s
}

//go:noinline
func Clip(s []byte) []byte {
	if len(s) >= 2 { return s[2:len(s):len(s)] }
	return s
}

//go:noinline
func Step(s []byte) []byte {
	if len(s) > 0 { s[0]++; return s[1:] }
	return s
}

func Need(s []byte) byte { _ = s[1]; return s[1] }
`

func TestBoundedTrim(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", trimLibrary)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
//go:noinline
func Wrap(s []byte, left bool) []byte {
	v:=s[:]
	cropped:=leaf.Crop(v, left)
	return cropped
}
`)
	write(t, dir, "main.go", `package main
import (
	"example.org/check/leaf"
	"example.org/check/mid"
)
func main() {
	s := make([]byte, 4, 7)
	s[0], s[1], s[2] = 12, 20, 30
	a := mid.Wrap(s, true)
	b := mid.Wrap(s, false)
	println(a[0], leaf.Need(b), len(a), cap(b))
	c := leaf.Middle(s)
	d := leaf.Clip(s)
	println(c[0], d[1], len(c), cap(c), cap(d))
	v := leaf.Step(s)
	w := leaf.Step(v)
	println(s[0], s[1], w[0])
}`)
	checkProfiles(t, dir, "20 20 3 7\n20 0 1 2 2\n13 21 30\n")
}

func TestRejectBoundedTrim(t *testing.T) {
	for _, tc := range []struct{ name, view, want string }{
		{"short", "v := leaf.Crop(s, true); println(leaf.Need(v))", "cannot prove required slice length"},
		{"unknown origin", "v := leaf.Crop(s, true); a := v[:1:1]; leaf.Add(a,s[1:2:2])", "overlapping exclusive"},
		{"nil return", "v := leaf.Maybe(s, true); println(leaf.Need(v))", "cannot prove required slice length"},
		{"zero return", "v := leaf.Prefix(s, true); println(leaf.Need(v))", "cannot prove required slice length"},
		{"composed trim", "v := leaf.Twice(s); println(leaf.Need(v))", "cannot prove required slice length"},
		{"variable trim", "v := leaf.Tail(s, 1); println(leaf.Need(v))", "cannot prove required slice length"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", trimLibrary+`
func Twice(s []byte) []byte {v:=Step(s);return Step(v)}
func Maybe(s []byte, yes bool) []byte { if yes { return s }; return nil }
func Prefix(s []byte, yes bool) []byte { if yes { return s }; return s[:0] }
func Tail(s []byte, i int) []byte { if i >= 0 && i <= len(s) { return s[i:] }; return s }
func Add(a,b []byte) { if len(a)>0 && len(b)>0 { a[0] += b[0] } }
`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main() { s := make([]byte, 3, 10); `+tc.view+` }`)
			rejectProfilesWith(t, dir, tc.want)
		})
	}
}

func TestStaleBoundedTrim(t *testing.T) {
	const decl = `
func Need(s []byte) byte { _ = s[1]; return s[1] }
//go:noinline
func Tail(s []byte) []byte {
	if len(s) >= 2 { return s[`
	const end = `:] }
	return s
}`
	checkStaleEffect(t, decl+"1"+end, decl+"2"+end,
		"s:=make([]byte,3);s[2]=42;v:=leaf.Tail(s);if leaf.Need(v)==42", "cannot prove required slice length")
}

func TestFullEndWindow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func run(s []byte) {
	if len(s) < 5 {return}
	a:=s[len(s)-5:len(s)-3:len(s)-1]
	b:=s[2:len(s)-1:len(s)-1]
	c:=s[len(s):len(s):len(s)]
	d:=s[1:len(s)-2:len(s)]
	a[1]=21
	b[1]=42
	println(d[0],b[1],len(a),cap(a),len(b),cap(b),len(c),cap(c),len(d),cap(d))
}
func main(){run(make([]byte,5,13))}`)
	checkProfiles(t, dir, "21 42 2 4 2 2 0 0 2 4\n")
}

func TestRejectFullEndWindow(t *testing.T) {
	for _, tc := range []struct{ name, expr string }{
		{"high exceeds max", "s[:len(s)-1:len(s)-2]"},
		{"reversed", "s[len(s)-1:len(s)-2:len(s)]"},
		{"other header", "s[1:len(s)-1:len(t)]"},
		{"unknown offset", "s[1:len(s)-1:len(s)-n]"},
		{"insufficient length", "s[2:len(s)-2:len(s)-1]"},
		{"maximum offset", "s[:len(s)-1:len(s)-9223372036854775807]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func sub(s,t []byte,n int) []byte {
	if len(s)>=3 {return `+tc.expr+`}
	return s
}
func main(){s:=make([]byte,3);r:=sub(s,nil,2);println(len(r))}`)
			rejectProfilesWith(t, dir, "without proven bounds")
		})
	}
}

// Every wrapper changes the position of the slice that supplies the
// result. The other slice is borrowed only for the duration of the call.
const reorderedViews = viewWindows + `
//go:noinline
func At(i int, scratch, data []int) []int {
 if len(scratch)>0{scratch[0]++}
 if i<0 || i>=len(data){return nil}
 return data[i:]
}
//go:noinline
func Split(i int, data []int) ([]int,[]int,bool) {
 if i<0 || i>len(data){return nil,nil,false}
 return data[:i],data[i:],true
}
//go:noinline
func Second[T any](a,b []T) []T {return b}
//go:noinline
func Set(a,b []int) []int { if len(b)>0{b[0]=4};return b }
`

func TestReorderedView(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", reorderedViews)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
//go:noinline
func Tail(work,data []int, i int) []int {return leaf.At(i,work,data)}
//go:noinline
func Parts(data []int,i int) ([]int,[]int,bool) {return leaf.Split(i,data)}
//go:noinline
func Pick[T any](x,y []T) []T{return leaf.Second(y,x)}
`)
	write(t, dir, "main.go", `package main
import (
 "example.org/check/leaf"
 "example.org/check/mid"
)
func main(){
 a:=leaf.Buffer()
 b:=leaf.Buffer()
 b[1]=11
 v:=mid.Tail(a,b,1)
 if a[0]!=1 || len(v)!=3 || v[0]!=11{return}
 leaf.Pair(a,v)
 if b[1]!=2{return}
 same:=leaf.Second(a,a)
 if len(same)!=4{return}
 u:=leaf.Second(a,b)
 u[2]=29
 p:=mid.Pick(b,a)
 if p[2]!=29{return}
 x,y,ok:=mid.Parts(b,2)
 if !ok || len(x)!=2 || len(y)!=2 || x[1]!=2 || y[0]!=29{return}
 z:=leaf.At(-1,a,b)
 if z!=nil{return}
 println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestReorderedViewReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"retained root", "v:=leaf.At(0,a,b);leaf.Pair(v,b)"},
		{"generic overlap", "v:=leaf.Second(a,b);leaf.Pair(v,b)"},
		{"source write", "v:=leaf.Set(b,b);_=len(v)"},
		{"non-source write", "v:=leaf.At(0,b,b);_=len(v)"},
		{"tuple", "_,v,_:=leaf.Split(1,b);leaf.Pair(v,b)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", reorderedViews)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){a:=leaf.Buffer();b:=leaf.Buffer();_=len(a);`+tc.body+"}")
			rejectProfilesWith(t, dir, "overlapping exclusive")
		})
	}
}

func TestStaleViewSource(t *testing.T) {
	const decl = `
func Pair(a,b []int){ if len(a)>0 && len(b)>0 {a[0]=1;b[0]=2} }
//go:noinline
func View(a,b []int)[]int{return `
	checkStaleEffect(t, decl+"b}", decl+"a}",
		"a:=make([]int,2);b:=make([]int,3);v:=leaf.View(a,b);leaf.Pair(a,v);if b[0]==2",
		"overlapping exclusive")
}

// Lifting the callback can insert zero, one or several parameters
// before the source of the result.
const callbackProjection = `package leaf

func Trim(skip func(int) bool, s []int) []int {
 if len(s)>0 && skip(s[0]){return s[1:]}
 return s
}
func Pair(a,b []int){if len(a)>0 && len(b)>0{a[0]=1;b[0]=2}}
`

func TestCallbackViewSource(t *testing.T) {
	for _, tc := range []struct{ name, fn string }{
		{"direct", "positive"},
		{"capture", "func(n int)bool{return n>lo}"},
		{"two captures", "func(n int)bool{return lo<n && n<hi}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", callbackProjection)
			const src = `package main
import "example.org/check/leaf"
func positive(n int)bool{return n>0}
func run(lo,hi int){
 s:=make([]int,3)
 s[0]=5
 v:=leaf.Trim(`
			binding := src + tc.fn + `,s)
`
			write(t, dir, "main.go", binding+`
 if len(v)!=2{return}
 v[0]=9
 if s[1]==9{println("pass")}
}
func main(){run(4,6)}`)
			checkProfiles(t, dir, "pass\n")
			write(t, dir, "main.go", binding+`
 leaf.Pair(s,v)
}
func main(){run(4,6)}`)
			rejectProfilesWith(t, dir, "overlapping exclusive")
		})
	}
}

func TestReturnedViewChain(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "bytes"

func Value(sep, line []byte) []byte {
	trimmed := bytes.TrimSpace(line)
	_, value, ok := bytes.Cut(trimmed, sep)
	if !ok { return nil }
	return bytes.TrimSpace(value)
}

func Fields[T any](s []T) ([]T, []T, bool) {
	if len(s)==0 { return nil, nil, false }
	a := s[:1]
	b := s[1:]
	return a,b,true
}

func Tail[T any](s []T) []T {
	_,rest,_ := Fields(s)
	view := rest[:]
	return view
}

func Next(s []byte) ([]byte, []byte, bool) {
	value := Tail(s)
	return Fields(value)
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main() {
	line:=[]byte("  abc = def   ")
	sep:=[]byte("=")
	v:=leaf.Value(sep,line)
	if len(v)!=3 || v[0]!='d' || v[2]!='f' {return}
	key,rest,ok:=leaf.Next(v)
	if !ok || len(key)!=1 || key[0]!='e' || len(rest)!=1 {return}
	rest[0]='g'
	if line[10]!='g'{return}
	no:=leaf.Value(sep,v)
	if no==nil {println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestViewCapacity(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Pick(ignore,s []byte)[]byte{if len(s)>0{return s[1:]};return s}
func Parts(s []byte)([]byte,[]byte,bool){if len(s)>0{return s[:1],s[1:],true};return s,s,false}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func tail(s []byte)[]byte{
	_,t,_:=leaf.Parts(s)
	return t
}
func main(){
	x:=[]byte("abc")
	y:=make([]byte,3,17)
	v:=leaf.Pick(x,y)
	w:=tail(x)
	if cap(v)==16 && len(w)==2 && w[0]=='b'{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestViewCapacityReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"result", "v:=leaf.Tail(s);println(cap(v))"},
		{"first", "a,_,_:=leaf.Parts(s);println(cap(a))"},
		{"second", "_,b,_:=leaf.Parts(s);println(cap(b))"},
		{"nested", "v:=leaf.Tail(s);w:=leaf.Tail(v);println(cap(w))"},
		{"observed by callee", "v:=leaf.Test(s);println(len(v))"},
		{"observed projection", "println(leaf.Space(s))"},
		{"other input", "v:=leaf.Pick(s,t);println(len(v))"},
		{"local", "v:=local(s);println(cap(v))"},
		{"spare", "v:=leaf.Head(s);println(len(v))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
func Tail(s []byte)[]byte{if len(s)>0{return s[1:]};return s}
func Parts(s []byte)([]byte,[]byte,bool){if len(s)>0{return s[:1],s[1:],true};return s,s,false}
func Test(s []byte)[]byte{if cap(s)>len(s){return nil};return s}
func Pick(t,s []byte)[]byte{if cap(t)>len(t){return nil};return s}
func Space(s []byte)int{v:=Tail(s);return cap(v)}
func Head(s []byte)[]byte{return s[:2]}`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func local(s []byte)[]byte{return leaf.Tail(s)}
func main(){s:=[]byte("abc");t:=make([]byte,2);_=len(t);`+tc.body+"}")
			rejectProfilesWith(t, dir, "capacity affected by slice lowering")
		})
	}
}

func TestStaleViewCapacity(t *testing.T) {
	const decl = "func Tail(s []byte)[]byte{"
	const body = "if len(s)>0{return s[1:]};return s}"
	checkStaleEffect(t, decl+body, decl+"if cap(s)>len(s){return nil};"+body,
		`s:=[]byte("abc");v:=leaf.Tail(s);if len(v)==2`, "capacity affected by slice lowering")
}
