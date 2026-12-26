// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"strings"
	"testing"
)

// Check nil, empty, zero-capacity, stack and dynamically grown inputs.
// The generic body and the separately compiled helper have the same
// transfer contract but different behavior on a nil argument.
func TestCloneResults(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Duplicate(src []byte)[]byte{return append([]byte{},src...)}
func Copy(src []byte)[]byte{if src==nil{return nil};return append([]byte{},src...)}
`)
	write(t, dir, "main.go", `package main
import (
	"example.org/check/leaf"
	"slices"
)
type bytes []byte
//go:noinline
func empty()bool{
	var zero []byte
	n:=slices.Clone(zero)
	m:=leaf.Copy(zero)
	z:=leaf.Duplicate(zero)
	a:=make([]byte,0,65536)
	b:=slices.Clone(a)
	if n!=nil||m!=nil||z==nil||b==nil||cap(z)!=0||cap(b)!=0{return false}
	b=append(b,7)
	n=append(n,8)
	return b[0]==7&&n[0]==8
}
func check()bool{
	a:=make([]byte,4)
	copy(a,"test")
	b:=slices.Clone(a)
	c:=leaf.Copy(b)
	d:=leaf.Duplicate(a[1:])
	b[0]='b'
	clear(a)
	if c[0]!='t'||b[0]!='b'||a[0]!=0||d[0]!='e'{return false}
	c=append(c,b...)
	return len(c)==8&&c[4]=='b'
}
func named()bool{
	a:=make(bytes,2)
	a[1]=9
	b:=slices.Clone(a)
	a[1]=8
	return b[1]==9
}
func loop()bool{
	var s []int
	for i:=range 1024{s=append(s,i)}
	for i:=range 3 {
		x:=slices.Clone(s)
		if i==0{continue}
		clear(s)
		if len(x)==1024&&x[1023]==1023{break}
		return false
	}
	return true
}
func main(){if empty()&&check()&&named()&&loop(){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestCloneReject(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"effect", "func f(s []int)[]int{s[0]=9;return append([]int{},s...)}", "a:=make([]int,1);b:=f(a);_=len(b)"},
		{"nil returns source", "func f(s []int)[]int{if s==nil{return s};return append([]int{},s...)}", "var a []int;b:=f(a);_=len(b)"},
		{"wrong guard", "func f(s []int)[]int{if s!=nil{return nil};return append([]int{},s...)}", "var a []int;b:=f(a);_=len(b)"},
		{"nonempty destination", "func f(s []int)[]int{return append([]int{1},s...)}", "var a []int;b:=f(a);_=len(b)"},
		{"hidden evaluation", "func g()int{return 1};func f(s []int)[]int{return append([]int{g()},s...)}", "var a []int;b:=f(a);_=len(b)"},
		{"capacity observation", "func read(s []int)int{return len(s)}", "var s []int;s=append(s,1);if read(s)<cap(s){println(\"ok\")}"},
		{"discarded deferred", "func f(s []int)[]int{return append([]int{},s...)}", "var a []int;defer f(a)"},
		{"pointer payload", "func f(s []*int)[]*int{return append([]*int{},s...)}", "var a []*int;b:=f(a);_=len(b)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.decl+"\nfunc main(){"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v\n%s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected rejection: %v\n%s", err, out)
			}
		})
	}
}

func TestLocalClones(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func duplicate(src []byte)[]byte{return append([]byte(nil),src...)}
func local(s []byte)bool{
	a:=append([]byte(nil),s...)
	b:=append([]byte{},s...)
	if b==nil||len(a)!=len(s)||len(b)!=len(s){return false}
	if len(s)==0{return a==nil&&cap(a)==0&&cap(b)==0}
	clear(s)
	return len(a)>0&&len(b)>0&&a[0]==7&&b[0]==7
}
func loop()bool{
	for i:=range 3{
		v:=append([]byte(nil),"abcdef"...)
		if i==1{continue}
		if v[5]!='f'{return false}
	}
	return true
}
func main(){
	var zero []byte
	empty:=make([]byte,0,4)
	a:=duplicate(empty)
	b:=duplicate([]byte{1,2,3})
	if a==nil&&b[2]==3&&local(zero)&&local(empty)&&local([]byte{7})&&loop(){println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// Exercise every supported element width through size-class boundaries,
// including a last element copied into an independent allocation.
func TestCloneCapacity(t *testing.T) {
	for _, elem := range []string{"byte", "uint16", "int32", "int64", "bool"} {
		t.Run(elem, func(t *testing.T) {
			dir := setup(t)
			v := "element(i)"
			if elem == "bool" {
				v = "i%2==0"
			}
			write(t, dir, "main.go", fmt.Sprintf(`package main
import "slices"
type element %s
func main(){
	var s []element
	var h uint64
	for i:=range 4097 {
		s=append(s,%s)
		a:=slices.Clone(s)
		b:=append([]element(nil),s...)
		if !slices.Equal(s,a)||!slices.Equal(s,b){return}
		h=h*16777619+uint64(cap(a))
		h=h*16777619+uint64(cap(b))
	}
	for i:=range uint(64){
		if h&(1<<i)==0 {print("0")}else{print("1")}
	}
	println("ok")
}`, elem, v))
			if out := compareAppendOutput(t, dir); len(out) != 67 || !strings.HasSuffix(out, "ok\n") {
				t.Fatalf("invalid trace %q", out)
			}
		})
	}
}

// Test the exact loop accepted by the bulk comparison and near misses
// with different semantics. A side effect in a condition initializer
// must still run on every visited element.
func TestSliceEqual(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "slices"
func equal(a,b []int64)bool{
	if len(a)!=len(b){return false}
	for i:=range a{if a[i]!=b[i]{return false}}
	return true
}
func counted(a,b []int64,n *int)bool{
	if len(a)!=len(b){return false}
	for i:=range a{if *n++;a[i]!=b[i]{return false}}
	return true
}
func first(a,b []int64)bool{
	if len(a)!=len(b){return false}
	for i:=range a{if a[i]!=b[0]{return false}}
	return true
}
func main(){
	var zero []int64
	a:=make([]int64,33)
	b:=make([]int64,33)
	if !equal(zero,a[:0])||equal(zero,b)||!equal(a,b)||!slices.Equal(a,a){return}
	b[32]=1<<61
	var count int
	if equal(a,b)||slices.Equal(a,b)||counted(a,b,&count)||count!=33||!first(a,b){return}
	b[0]=1
	if counted(a,b,&count)||count!=34{return}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
	if out, err := build(t, dir, "-ownership", "-gcflags=example.org/check=-m=2"); err != nil || !strings.Contains(out, "ownership: bulk slice equality in equal") || strings.Contains(out, "bulk slice equality in counted") || strings.Contains(out, "bulk slice equality in first") {
		t.Fatalf("unexpected equality lowering: %v\\n%s", err, out)
	}
}

// A conversion copies the slice header. Treating that copy as a fresh
// nil slice would let append retire storage still in use by the copy.
func TestCloneConvertedAlias(t *testing.T) {
	const program = `package main
type data []byte
func main(){var b []byte;b=append(b,"abc"...);`
	for _, tc := range []struct{ name, body, want string }{
		{"growth", `p:=data(b);b=append(b,"abcdefgh"...);println(string(p))`, "abc"},
		{"fixed arguments", `p:=data(b);b=append(b,1,2,3,4,5,6,7,8,9);println(string(p))`, "abc"},
		{"alias", `p:=data(b);q:=p;b=append(b,"abcdefgh"...);println(string(q))`, "abc"},
		{"round trip", `p:=data(b);q:=[]byte(p);b=append(b,"abcdefgh"...);println(string(q))`, "abc"},
		{"field", `p:=data(b);r:=struct{p data}{p};b=append(b,"abcdefgh"...);println(string(r.p))`, "abc"},
		{"shared write", `p:=data(b);copy(p,"xyz");println(string(b))`, "xyz"},
		{"write after growth", `p:=data(b);b=append(b,"abcdefgh"...);copy(p,"xyz");println(string(b))`, "abcabcdefgh"},
		{"loop", `p:=data(b);for range 16{b=append(b,b...)};println(string(p))`, "abc"},
		{"preserve capacity", `p:=data(b);q:=[]byte(p);println(len(q),cap(q)==cap(b))`, "3 true"},
		{"limited", `v:=b[:1:1];p:=data(v);b=append(b,"abcdefgh"...);println(len(p),cap(p),p[0])`, "1 1 97"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", program+tc.body+"}")
			checkProfiles(t, dir, tc.want+"\n")
		})
	}
	for _, tc := range []struct{ name, body string }{
		{"view", `p:=data(b[:]);b=append(b,"abcdefgh"...);println(string(p))`},
		{"second append", `p:=data(b);p=append(p,"xyz"...);println(string(b),string(p))`},
		{"reassigned", `p:=data(b);p=nil;println(len(p))`},
		{"overlap", `p:=data(b);mutate(p,b)`},
		{"implicit overlap", `p:=data(b);mutate(b,p)`},
		{"deferred conversion", `p:=data(b);defer consume(p);b=append(b,"abcdefgh"...)`},
		{"worker conversion", `p:=data(b);go consume(p);b=append(b,"abcdefgh"...)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", program+tc.body+`}
func mutate(a data,b []byte){clear(a);clear(b)}
func consume(a []byte){clear(a)}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestCloneTypedNil(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type data []byte
func main(){
	n:=data(nil)
	e:=data{}
	p:=append(data(nil),e...)
	q:=append(data{},n...)
	if n!=nil||e==nil||p!=nil||q==nil{return}
	n=append(n,"abc"...)
	r:=append(data(nil),n...)
	n[0]='x'
	if string(r)=="abc"&&string(n)=="xbc"{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}
