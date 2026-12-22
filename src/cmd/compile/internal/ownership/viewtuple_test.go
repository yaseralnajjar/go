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

// A split can distinguish nil and empty results. Even an empty prefix
// can retain enough capacity to reach the rest of the source.
func TestSliceTupleCut(t *testing.T) {
	dir := setup(t)
	var src, want strings.Builder
	src.WriteString(`package main
import "bytes"
func show(s []byte) {
	text:=string(s);println(len(s),cap(s),s==nil,text)
}
func check(s,sep []byte) {
	a,b,ok:=bytes.Cut(s,sep)
	println(ok)
	show(a)
	show(b)
	c,d,ok:=bytes.CutLast(s,sep)
	println(ok)
	show(c)
	show(d)
	e,ok:=bytes.CutPrefix(s,sep)
	println(ok)
	show(e)
	f,ok:=bytes.CutSuffix(s,sep)
	println(ok)
	show(f)
}
func main(){
	var empty []byte
	check(empty,empty)
`)
	show := func(s []byte) {
		fmt.Fprintln(&want, len(s), cap(s), s == nil, string(s))
	}
	check := func(s, sep []byte) {
		a, b, ok := bytes.Cut(s, sep)
		fmt.Fprintln(&want, ok)
		show(a)
		show(b)
		c, d, ok := bytes.CutLast(s, sep)
		fmt.Fprintln(&want, ok)
		show(c)
		show(d)
		e, ok := bytes.CutPrefix(s, sep)
		fmt.Fprintln(&want, ok)
		show(e)
		f, ok := bytes.CutSuffix(s, sep)
		fmt.Fprintln(&want, ok)
		show(f)
	}
	check(nil, nil)
	for _, text := range []string{"", "a", "aaaa", "aba", "one::two::", "::", "\x00\xff\x00", "🌏界🌏"} {
		for _, sep := range []string{"", "a", "aa", "::", "aba", "\x00", "\xff", "🌏", "missing"} {
			data := make([]byte, len(text), len(text)+5)
			copy(data, text)
			check(data, []byte(sep))
			fmt.Fprintf(&src, "{ s:=make([]byte,%d,%d);copy(s,%q);sep:=%#v;check(s,sep) }\n", len(data), cap(data), text, []byte(sep))
		}
	}
	src.WriteString("}")
	write(t, dir, "main.go", src.String())
	checkProfiles(t, dir, want.String())
}

const tupleLibrary = `package leaf
func Parts(s []int)([]int,[]int,bool){
	if len(s)>1{return s[:1],s[1:],true}
	return s,nil,false
}
func Either(s []int, flag bool)([]int,bool) {
	if flag{return s,true}
	return nil,false
}
func Write(a,b []int){if len(a)>0 && len(b)>0 {a[0]=1;b[0]=2}}
`

func TestSliceTupleBindings(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", tupleLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func edit(s []int){
	a,b,ok:=leaf.Parts(s)
	if !ok{return}
	if len(a)>0 && len(b)>0 {a[0]=7;b[0]=8}
	_,c,ok:=leaf.Parts(s)
	if ok && len(c)>0 {c[0]+=1}
}
func main(){
	s:=make([]int,3,8)
	edit(s)
	x,ok:=leaf.Either(s,true)
	println(ok,len(x),cap(x),s[0],s[1])
	y,ok:=leaf.Either(s,false)
	println(ok,y==nil)
}`)
	checkProfiles(t, dir, "true 3 8 7 9\nfalse true\n")
}

func TestChainedSliceTuples(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bytes"
func main(){
	line:=[]byte{'a',':','b',':','c',':','d'}
	sep:=[]byte{':'}
	a,tail,ok:=bytes.Cut(line,sep)
	b,rest,ok2:=bytes.Cut(tail,sep)
	c,d,ok3:=bytes.CutLast(rest,sep)
	if ok && ok2 && ok3 && len(a)==1 && len(b)==1 && len(c)==1 && len(d)==1 {
		a[0]='A'
		b[0]='B'
		c[0]='C'
		d[0]='D'
		out:=string(line)
		println(out,cap(a),cap(b),cap(c),cap(d))
	}
}`)
	checkProfiles(t, dir, "A:B:C:D 7 5 3 1\n")
}

func TestProjectedTupleSource(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bytes"
func main(){
	line:=[]byte{'[','a','=', 'b',':','c',']'}
	content:=line[1:6:6]
	eq:=[]byte{'='}
	colon:=[]byte{':'}
	key,tail,ok:=bytes.Cut(content,eq)
	rest:=tail[:]
	a,b,end:=bytes.Cut(rest,colon)
	if ok && end && len(key)==1 && len(a)==1 && len(b)==1{
		key[0]='A'
		a[0]='B'
		b[0]='C'
		out:=string(line)
		println(out,cap(key),cap(a),cap(b))
	}
}`)
	checkProfiles(t, dir, "[A=B:C] 5 3 1\n")
}

func TestSliceTupleReject(t *testing.T) {
	const start = "s:=make([]int,3);"
	const split = start + "a,b,_:=leaf.Parts(s);"
	for _, tc := range []struct{ name, body string }{
		{"projected overlap", start + "x:=s[1:];a,_,_:=leaf.Parts(x);leaf.Write(a,s)"},
		{"projected growth", start + "x:=s[1:];a,_,_:=leaf.Parts(x);s=append(s,1);println(len(a))"},
		{"transitive overlap", split + "c,_,_:=leaf.Parts(b);leaf.Write(a,c)"},
		{"transitive source overlap", split + "c,_,_:=leaf.Parts(b);_=len(a);leaf.Write(c,s)"},
		{"overlapping views", split + "leaf.Write(a,b)"},
		{"root and suffix", split + "_=len(a);leaf.Write(b,s)"},
		{"same view", split + "_=len(b);leaf.Write(a,a)"},
		{"shared pointer", start + "p:=&s[0];a,_,_:=leaf.Parts(s);if len(a)>0{a[0]=9};_=*p"},
		{"late pointer", split + "_=len(a);p:=&s[1];if len(b)>0{b[0]=9};_=*p"},
		{"rebind", split + "a=b;_=len(a)"},
		{"replace root", split + "s=make([]int,4);println(len(a),len(b),len(s))"},
		{"grow root", split + "s=append(s,5);println(len(a),len(b))"},
		{"grow owned root", "s:=make([]int,131073);a,b,_:=leaf.Parts(s);s=append(s,1);println(len(a),len(b))"},
		{"grow view", split + "a=append(a,1);println(len(a),len(b))"},
		{"retained", split + "defer func(){println(len(a),len(b))}()"},
		{"worker", split + "go func(){println(len(a),len(b))}()"},
		{"temporary", "a,_,_:=leaf.Parts(make([]int,3));println(len(a))"},
		{"reused result", start + "a:=s; a,b,_:=leaf.Parts(s);println(len(a),len(b))"},
		{"no guard", split + "println(a[0],b[0])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", tupleLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){`+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected ownership rejection: %v %s", err, out)
			}
		})
	}
}

func TestGenericTupleSource(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Split[S ~[]T, T any](s S, i int) (S,S,bool) {
	if i>=0 && i<=len(s) {return s[:i:i],s[i:],true}
	return s,nil,false
}
func Forward[S ~[]T,T any](s S,i int) (S,S,bool) { return Split(s,i) }
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type block []byte
func main(){
	s:=make(block,4,6)
	left,right,ok:=leaf.Forward(s,2)
	if !ok || len(left)!=2 || len(right)!=2{return}
	left[0]=5
	right[0]=7
	a,b,miss:=leaf.Split(right,-1)
	if !miss && b==nil && len(a)==2{
		println(s[0],a[0],cap(left),cap(right))
	}
	t:=make([]int,3,4)
	x,y,again:=leaf.Split(t,3)
	println(len(x),len(y),cap(x),cap(y),again)
}`)
	checkProfiles(t, dir, "5 7 2 4\n3 0 3 1 true\n")
}

func TestForwardTupleSource(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "bytes"
func Cut(s,sep []byte)([]byte,[]byte,bool){return bytes.Cut(s,sep)}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func split(s,sep []byte)([]byte,[]byte,bool){
	if len(s)==0{return s,nil,false}
	return leaf.Cut(s,sep)
}
func main(){
	s:=[]byte{1,2,3,4}
	sep:=[]byte{2}
	a,b,ok:=split(s,sep)
	if ok && len(a)>0 && len(b)>0{
		a[0]=5
		b[0]=6
		println(s[0],s[2],cap(a),cap(b))
	}
}`)
	checkProfiles(t, dir, "5 6 4 2\n")
}

func TestSecondTupleSource(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func cut[T any](s []T)([]T,[]T,bool){return s,nil,false}
func f(s,t []int) ([]int,[]int,bool){return cut(t)}
func g[T any](s,t []T) ([]T,[]T,bool){return cut(t)}
func main(){
	s:=make([]int,2)
	t:=make([]int,4)
	a,b,ok:=f(s,t)
	println(len(a),len(b),ok)
	c,d,again:=g(t,s)
	println(len(c),len(d),again)
}`)
	checkProfiles(t, dir, "4 0 false\n2 0 false\n")
}

func TestForwardTupleReject(t *testing.T) {
	for _, tc := range []struct{ name, decl string }{
		{"mixed aliases", "func f(s,t []int) ([]int,[]int,bool){x:=s[:];y:=t[:];return x,y,true}"},
		{"replaced alias", "func f(s,t []int) ([]int,[]int,bool){v:=s[:];v=t;return cut(v)}"},
		{"second reassigned", "func f(s,t []int) ([]int,[]int,bool){t=s;return cut(t)}"},
		{"reassigned input", "func f(s,t []int) ([]int,[]int,bool){s=t;return cut(s)}"},
		{"one wrong branch", "func f(s,t []int) ([]int,[]int,bool){if len(t)>0{return cut(t)};return cut(s)}"},
		{"fresh source", "func f(s,t []int) ([]int,[]int,bool){x:=make([]int,4);return cut(x)}"},
		{"generic mixed branches", "func f[T any](s,t []T) ([]T,[]T,bool){if len(t)>0{return cut(t)};return cut(s)}"},
		{"generic mixed", "func f[T any](s,t []T) ([]T,[]T,bool){return s,t,true}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func cut[T any](s []T)([]T,[]T,bool){return s,nil,false}
`+tc.decl+`
func main(){
	s:=make([]int,2)
	t:=make([]int,4)
	a,b,ok:=f(s,t)
	println(len(a),len(b),ok)
}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected ownership rejection: %v %s", err, out)
			}
		})
	}
}

func TestMixedViewResults(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Fields[T any](s []T)(int,[]T,bool,[]T,[]T) {
	if len(s)<2{return 0,nil,false,nil,s}
	a:=s[:1]
	b:=s[1:2]
	rest:=s[2:]
	return 2,a,true,b,rest
}
func Split[T any](s []T)(int,[]T,bool,[]T,[]T){return Fields(s)}
func Next(s []byte)(int,[]byte){
	n,_,_,_,v:=Split(s)
	return n,v
}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func parse(s []byte)(int,[]byte,bool,[]byte,[]byte){return leaf.Split(s)}
func main(){
	s:=[]byte("abcd")
	i,a,ok,b,r:=parse(s)
	if i!=2 || !ok || len(a)!=1 || a[0]!='a'||len(b)!=1||b[0]!='b'||len(r)!=2{return}
	r[0]='x'
	n,v:=leaf.Next(s)
	if n!=2 || len(v)!=2 || v[0]!='x' || s[2]!='x'{return}
	q:=make([]int,1)
	k,x,ok,y,z:=leaf.Split(q)
	if k==0 && x==nil && !ok && y==nil && len(z)==1{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestMixedViewReject(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"last overlap", "_,x,_,y:=split(a);write(x,y)", "overlapping exclusive"},
		{"source overlap", "_,_,_,y:=split(a);write(a,y)", "overlapping exclusive"},
		{"last capacity", `s:=[]byte("abc");_,_,_,y:=split(s);println(cap(y))`, "cannot observe a capacity"},
		{"reused result", "y:=a;_,_,ok,y:=split(a);println(ok,len(y))", "ownership:"},
		{"last bounds", "_,_,_,y:=split(a);println(y[0])", "ownership:"},
		{"replace input", "_,_,_,y:=split(a);a=append(a,1);println(len(y))", "ownership:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func split(s []byte)(int,[]byte,bool,[]byte){return len(s),s,true,s}
func write(x,y []byte){if len(x)>0 && len(y)>0{x[0]=1;y[0]=2}}
func main(){a:=make([]byte,131073);_=len(a);`+tc.body+"}")
			rejectProfilesWith(t, dir, tc.want)
		})
	}
}

func TestViewWithMetadata(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type meta struct{size int; ok bool}
func read(s []byte) (meta,[]byte,[2]int) {
	m:=meta{len(s),len(s)>0}
	dims:=[2]int{len(s),0}
	return m,s,dims
}
func main(){
	s:=[]byte("abc")
	m,p,d:=read(s)
	if m.ok && m.size==3 && len(p)==3 && d[0]==3{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

const errorViewLibrary = `package leaf
import "io"

func Take(n int,s []byte)(int,[]byte,error) {
	if n<0{return 0,nil,io.ErrShortBuffer}
	if n>len(s){return len(s),s,io.ErrUnexpectedEOF}
	return n,s[:n],nil
}
func Forward(n int,s []byte)(int,[]byte,error){return Take(n,s)}
func Prefix(n int,s []byte)([]byte,error){
	_,v,err:=Forward(n,s)
	return v,err
}
`

func TestErrorView(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", errorViewLibrary)
	write(t, dir, "main.go", `package main
import("example.org/check/leaf";"io")
func take(n int,s []byte)(int,[]byte,error){return leaf.Forward(n,s)}
func main(){
	s:=[]byte("abc")
	n,v,err:=take(5,s)
	if err!=io.ErrUnexpectedEOF || n!=3 || len(v)!=3 || v[2]!='c'{return}
	v[0]='x'
	q,e:=leaf.Prefix(2,s)
	if e!=nil || len(q)!=2 || q[0]!='x'{return}
	x,fail:=leaf.Prefix(-1,s)
	if x!=nil || fail!=io.ErrShortBuffer{return}
	_,empty,_:=leaf.Take(0,s)
	if empty!=nil && len(empty)==0{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// The error value does not determine whether the slice is owned.
// Mutating either buffer must leave the other one unchanged.
func TestErrorOwnedSlice(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "io"
func f(a []byte)([]byte,error){
	v:=make([]byte,3)
	copy(v,a)
	return v,io.EOF
}
func main(){
	a:=make([]byte,131073)
	a[0]=7
	v,e:=f(a)
	a[0]=8
	if e!=io.EOF||len(v)!=3||v[0]!=7{return}
	v[0]=9
	if a[0]==8{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestErrorViewReject(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"two inputs", "func f(a,b []byte)([]byte,error){if len(a)==0{return b,nil};return a,io.EOF}", "v,e:=f(a,b);println(len(v),e==nil)"},
		{"mixed ownership", "func f(a []byte)([]byte,error){v:=make([]byte,3);if len(a)==0{return a,nil};return v,io.EOF}", "v,e:=f(a);println(len(v),e==nil)"},
		{"error case overlap", "", "v,e:=leaf.Prefix(100,a);if e!=nil{pair(a,v)}"},
		{"discard status", "", "v,_:=leaf.Prefix(3,a);pair(v,a)"},
		{"spare capacity", "", `s:=[]byte("abc");v,_:=leaf.Prefix(1,s);println(cap(v))`},
		{"unguarded length", "", "v,e:=leaf.Prefix(0,a);if e==nil{println(v[0])}"},
		{"retained result", "", "v,e:=leaf.Prefix(2,a);a=append(a,1);println(len(v),e==nil)"},
		{"borrowed message", "func f(s []byte)([]byte,error){return s,errors.New(string(s))}", "v,e:=f(a);println(len(v),e==nil)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", errorViewLibrary)
			imports := "example.org/check/leaf"
			if tc.decl != "" {
				imports = "io"
			}
			if strings.Contains(tc.decl, "errors.") {
				imports = "errors"
			}
			write(t, dir, "main.go", `package main
import "`+imports+`"
func pair(a,b []byte){if len(a)>0&&len(b)>0{a[0]=1;b[0]=2}}
`+tc.decl+`
func main(){a:=make([]byte,131073);b:=make([]byte,1);_=len(a);_=len(b);`+tc.body+"}")
			rejectProfilesWith(t, dir, "ownership:")
		})
	}
}

func TestStaleErrorView(t *testing.T) {
	const decl = `
func Pair(a,b []byte){if len(a)>0 && len(b)>0{a[0]=1;b[0]=2}}
//go:noinline
func Choose(a,b []byte)([]byte,error){return `
	checkStaleEffect(t, decl+"b,nil}", decl+"a,nil}",
		"a:=make([]byte,1);b:=make([]byte,2);v,err:=leaf.Choose(a,b);leaf.Pair(a,v);if err==nil && b[0]==2",
		"overlapping exclusive")
}

func TestNamedViewResults(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "io"
func Whole(data []byte)(token []byte){return data}
func Split(data []byte)(a,b []byte,ok bool){
	if len(data)==0{return nil,nil,false}
	return data[:1],data[1:],true
}
func Next(data []byte)(advance int,token []byte,err error){
	if len(data)==0{return 0,nil,io.EOF}
	return 1,data[:1],nil
}`)
	write(t, dir, "main.go", `package main
import ("example.org/check/leaf"; "io")
func main(){
	p:=make([]byte,131073)
	p[0]=42
	w:=leaf.Whole(p)
	a,b,ok:=leaf.Split(w)
	if !ok||len(a)!=1||len(b)!=131072||a[0]!=42{return}
	n,v,e:=leaf.Next(p)
	if n!=1||e!=nil||len(v)!=1||v[0]!=42{return}
	empty:=make([]byte,0)
	m,q,err:=leaf.Next(empty)
	if m==0&&len(q)==0&&err==io.EOF{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRejectNamedViewResults(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"assigned", "v=b;return a,true"},
		{"bare", "v=b;return"},
		{"address", "p:=&v;*p=b;return a,true"},
		{"defer", "defer func(){v=b}();return a,true"},
		{"two roots", "if len(a)==0{return b,false};return a,true"},
		{"fresh", "return make([]byte,2),true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func choose(a,b []byte)(v []byte,ok bool){`+tc.body+`}
func main(){a:=make([]byte,2);b:=make([]byte,3);v,ok:=choose(a,b);println(len(v),ok)}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestReturnedViewCalls(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Tail(p []byte)[]byte{if len(p)>0{return p[1:]};return p}
func Inner(p []byte)[]byte{if len(p)<2{return nil};return Tail(p[1:])}
func Token(p []byte)(advance int,token []byte,err error){
	if len(p)<3{return 0,nil,nil}
	return 3,Tail(p[:3]),nil
}
func Split(p []byte)(a,b []byte,ok bool){
	if len(p)<4{return nil,nil,false}
	return Tail(p[:2:2]),Tail(p[2:]),true
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	p:=make([]byte,131073)
	p[1]=10;p[2]=20;p[3]=12
	n,t,e:=leaf.Token(p)
	if n!=3||len(t)!=2||e!=nil||t[1]!=20{return}
	q:=leaf.Inner(p)
	if len(q)!=131071||q[0]!=20{return}
	a,b,ok:=leaf.Split(p)
	if !ok||len(a)!=1||len(b)!=131070||cap(a)!=1{return}
	if int(a[0])+int(t[1])+int(b[0])==42{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRejectReturnedViewCalls(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"unchecked high", "return 1,tail(a[:2]),nil"},
		{"unchecked low", "return 1,tail(a[1:]),nil"},
		{"wrong argument", "if len(a)>0{return 0,tail(a[:1]),nil};return 1,tail(b),nil"},
		{"local input", "p:=make([]byte,4);return 1,tail(p[1:]),nil"},
		{"static precondition", "if len(a)>0{return 1,second(a[:1:1]),nil};return 0,nil,nil"},
		{"stale header", "a=b;return 1,tail(a[:]),nil"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func tail(p []byte)[]byte{if len(p)>0{return p[1:]};return p}
func second(p []byte)[]byte{return p[1:2]}
func f(a,b []byte)(int,[]byte,error){`+tc.body+`}
func main(){a:=make([]byte,1);b:=make([]byte,4);n,v,e:=f(a,b);println(n,len(v),e==nil)}`)
			rejectProfiles(t, dir)
		})
	}
}

// An error never ends a returned loan. The hidden dictionary cannot
// substitute for the source, even through another instantiated body.
func TestGenericErrorView(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/l.go", `package leaf
import "errors"
func Take[T ~int](p []T,n int)(int,[]T,error){
 if n>=0&&n<=len(p){return n,p[:n],nil}
 return len(p),p,errors.New("all")
}
func Relay[T ~int](p []T,n int)(int,[]T,error){return Take(p,n)}
`)
	const src = `package main
import "example.org/check/leaf"
type N int
func main(){
 p:=[]N{40,30}
 n,a,e:=leaf.Relay(p,3)
`
	write(t, dir, "main.go", src+`
 if n==2&&len(a)==2&&e!=nil&&e.Error()=="all"{a[0]++}
 m,b,f:=leaf.Relay(p,1)
 if m==1&&len(b)==1&&f==nil{b[0]++}
 println(p[0])
}`)
	checkProfiles(t, dir, "42\n")
	write(t, dir, "main.go", src+`
 if e!=nil{p=append(p,1);println(n,len(a))}
}`)
	rejectProfiles(t, dir)
}

func TestRejectGenericSliceContracts(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"mixed origins", "func Get[T ~int](p []T)([]T,[]T,error){a:=make([]T,1);return a,p,nil}", "p:=[]int{1};a,b,e:=Get(p);println(len(a),len(b),e==nil)"},
		{"duplicate", "func Get[T ~int](x T)([]T,[]T,error){a:=make([]T,1);return a,a,nil}", "a,b,e:=Get(1);println(len(a),len(b),e==nil)"},
		{"different sources", "func Get[T ~int](a,b []T)([]T,error){if len(a)>0{return a,nil};return b,nil}", "a:=[]int{1};b:=[]int{2};v,e:=Get(a,b);println(len(v),e==nil)"},
		{"unprotected", "func Get[T ~int](x T)([]T,error){a:=make([]T,1);if x<0{panic(1)};return a,nil}", "v,e:=Get(-1);println(len(v),e==nil)"},
		{"function value", "func Get[T ~int](x T)[]T{a:=make([]T,1);if x<0{panic(1)};return a}", "defer func(){recover()}();f:=Get[int];p:=&f;a:=(*p)(-1);println(len(a))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.decl+"\nfunc main(){"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}
