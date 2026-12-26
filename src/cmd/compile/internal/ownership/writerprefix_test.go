// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const writerLeaf = `package leaf
func slow(p []byte,n int)int{
	switch n{
	case 1:
		_=p[1]
		p[1]=2
		return 2
	default:
		_=p[3]
		p[3]=4
		return 4
	}
}
func Put(p []byte,n int)int{
	if n==0{p[0]=1;return 1}
	return slow(p,n)
}`

func TestWriterPrefix(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", writerLeaf)
	write(t, dir, "main.go", `package main
import ("example.org/check/leaf";"unicode/utf8")
func run(n int)bool{
	var dst [6]byte
	if 5<=n&&n<=6{
		b:=dst[1:n]
		for i:=range 3{leaf.Put(b,i)}
		return dst[1]==1&&dst[2]==2&&dst[4]==4
	}
	return false
}
func main(){
	var b [4]byte
	if run(5)&&run(6)&&utf8.EncodeRune(b[:],0x10ffff)==4&&b[0]==0xf4 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestWriterPrefixReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"short", "leaf.Put(a[:3],0)"},
		{"capacity", "b:=make([]byte,3,4);leaf.Put(b,1)"},
		{"offset", "if 4<=n&&n<=5{leaf.Put(a[1:n],1)}"},
		{"mutation", "if 4<=n&&n<=5{n--;leaf.Put(a[:n],1)}"},
		{"alias", "p:=&n;if 4<=n&&n<=5{*p=2;leaf.Put(a[:n],1)}"},
		{"narrowed", "if 4<=uint8(n)&&uint8(n)<=5{leaf.Put(a[:n],1)}"},
		{"wrong edge", "if 4<=n&&n<=5{}else{leaf.Put(a[:n],1)}"},
		{"unknown high", "if 4<=n{leaf.Put(a[:n],1)}"},
		{"indirect", "f:=leaf.Put;fp:=&f;(*fp)(a[:],1)"},
		{"deferred", "defer leaf.Put(a[:],1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", writerLeaf)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\nfunc run(n int){var a [5]byte;_=a[0];"+tc.body+"}\nfunc main(){run(4)}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership", "-gcflags=all=-N -l"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}

const arrayLoans = `package main
func fill(a,b []byte){if len(a)>0&&len(b)>0{a[0]=1;b[0]=2}}
func set(a []byte,b *byte){if len(a)>0{a[0]=3;*b=4}}
func sum(a,b []byte)int{if len(a)>0&&len(b)>0{return int(a[0])+int(b[0])};return 0}
`

func TestArrayView(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", arrayLoans+`
func values(a [6]byte)int{
	x:=a[1:3:3]
	y:=a[3:]
	fill(x,y)
	set(x,&a[0])
	return sum(x,a[1:])+int(a[0])+int(y[0])
}
func main(){
	var a [6]byte
	v:=a[1:]
	a[1]=9
	if values(a)==12&&v[0]==9&&len(v)==5{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestArrayViewReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"owner", "x:=a[1:3];fill(x,a[2:])"},
		{"capacity", "x:=a[1:2];fill(x,a[4:])"},
		{"element", "x:=a[1:3];set(x,&a[1])"},
		{"sibling", "x:=a[1:3];y:=a[2:4];fill(x,y)"},
		{"unknown", "x:=a[n:];set(x,&a[1])"},
		{"append", "x:=a[:];x=append(x,0)"},
		{"rebind", "x:=a[:];x=a[1:];_=x[0]"},
		{"defer", "x:=a[1:3];defer fill(x,a[:1:1])"},
		{"captured", "x:=a[:];f:=func(){x[0]=1};f()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", arrayLoans+"func run(n int){var a [6]byte;"+tc.body+"}\nfunc main(){run(1)}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}

// A frame can own an allocation and borrow a stack array at once.
// Each trip through the loop must still address its own array.
func TestArrayViewInFrame(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", writerLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(s string)string{
	b:=make([]byte,0,len(s))
	for i:=range 3{
		var a [5]byte
		p:=a[1:]
		leaf.Put(p,i)
		b=append(b,p...)
	}
	return string(b)
}
func main(){s:=run("abcdefghijkl");if s=="\x01\x00\x00\x00\x00\x02\x00\x00\x00\x00\x00\x04"{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

// Fast and slow paths share the maximum length required by any store.
// A separate conditional store without a writer contract must still
// signal a short input to a recovering caller.
func TestWriterBoundaries(t *testing.T) {
	const source = `package leaf
func Put(p []byte,n int)int{
	if n<0 {p[6]=7;return 7}
	return encode(p,n)
}
func encode(p []byte,n int)int{
	if n==0 {p[1]=2;return 2}
	return last(p)
}
func last(p []byte)int{p[4]=5;return 5}
func Try(p []byte,n int)int{
	if n<0 {p[1]=2;return 2}
	return 0
}`
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", source)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(p []byte,n int)(v int){
	defer func(){if recover()!=nil{v=42}}()
	return leaf.Try(p,n)
}
func main(){
	var a [8]byte
	p:=a[:]
	p=p[1:]
	if leaf.Put(p,-1)!=7||leaf.Put(p,0)!=2||leaf.Put(p,1)!=5{return}
	if a[7]!=7||a[2]!=2||a[5]!=5{return}
	if run(p[:1],-1)==42&&run(p[:1],1)==0&&run(p,-1)==2{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){p:=make([]byte,7);v:=p[:];v=v[1:];leaf.Put(v,0)}`)
	rejectProfilesWith(t, dir, "cannot prove required slice length")
}
