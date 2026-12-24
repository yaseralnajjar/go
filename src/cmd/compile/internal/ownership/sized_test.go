// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestSizedSlice(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "slices"
type words []uint16
func check(s words)bool{
	a:=make(words,len(s))
	b:=make(words,0,len(s))
	c:=make([]byte,len(s))
	if a==nil||b==nil||c==nil||len(a)!=len(s)||len(b)!=0||cap(a)!=len(s)||cap(b)!=len(s)||cap(c)!=len(s){return false}
	for i,x:=range s{
		if a[i]!=0||c[i]!=0{return false}
		a[i]=x
		c[i]=byte(x)
	}
	b=append(b,a...)
	if !slices.Equal(a,s)||!slices.Equal(b,s){return false}
	a=append(a,b...)
	return len(a)==len(s)*2
}
func text(s string)bool{
	b:=make([]byte,len(s))
	if copy(b,s)!=len(s){return false}
	for i:=range len(s){if b[i]!=s[i]{return false}}
	return b!=nil
}
func main(){
	var s words
	if !check(s)||!text("")||!text("test"){return}
	for i:=range 10001{
		s=append(s,uint16(i+1))
		if i<16||i==128||i==2048||i==4096||i==10000 {
			if !check(s)||!check(s){return}
		}
	}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

// A guard on an immutable count still applies after a header change.
// The initializer supplies the lower bound, the guard the upper bound.
func TestSizedSavedCount(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func reserve(src []byte) int {
	s:=make([]byte,len(src))
	n:=len(s)+1
	if n>8{return -1}
	s=append(s,1,2)
	b:=make([]int,1,n)
	return cap(b)+len(s)
}
func main(){println(reserve(nil),reserve(make([]byte,7)),reserve(make([]byte,8)))}`)
	checkProfiles(t, dir, "3 17 -1\n")
}

func TestSizedViewGrowth(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func fromLength(s []byte)bool{
 a:=make([]byte,len(s))
 v:=a[:]
 a=append(a,1)
 if len(a)>0{a[0]=7}
 return len(v)==len(s)&&(len(v)==0||v[0]==0)
}
func main(){
 for n:=range 9{
    data:=make([]byte,n)
    if !fromLength(data){return}
 }
 large:=make([]byte,8193)
 if fromLength(large){println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestSizedSliceReject(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"upper missing", "k:=max(0,n);a:=make([]byte,k);_=a"},
		{"lower missing", "k:=min(100,max(n,n-1));a:=make([]byte,k);_=a"},
		{"unbounded arm", "k:=max(0,min(100,n),n);a:=make([]byte,k);_=a"},
		{"large product", "k:=min(max(0,n),1<<48);a:=make([]int,k);_=a"},
		{"wrap before clamp", "k:=min(8,max(n,0)*2);a:=make([]byte,k);_=a"},
		{"arbitrary count", "a:=make([]int,n);_=a"},
		{"wider result", "a:=make([]uint64,len(s));_=a"},
		{"saved capacity too small", "k:=len(s)+1;if k>8{return};a:=make([]int,2,k);_=a"},
		{"guard on new length", "v:=make([]byte,len(s));k:=len(v)+1;v=nil;if len(v)>8{return};a:=make([]int,k);_=a"},
		{"unproved capacity", "a:=make([]byte,1,len(s));_=a"},
		{"changed source", "var x []byte;a:=make([]byte,len(x));x=append(x,1);for i:=range x{_=a[i]}"},
		{"empty length", "a:=make([]byte,0,len(s));for i:=range s{_=a[i]}"},
		{"old view is shorter", "a:=make([]byte,len(s));v:=a[:];a=append(a,1);_=v[len(s)]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
//go:noinline
func check(s []byte,n int){`+tc.code+`}
func main(){var s []byte;check(s,1)}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership", "-gcflags=all=-N -l"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected rejection: %v %s", err, out)
			}
		})
	}
}

func TestForwardedCapacity(t *testing.T) {
	for _, use := range []string{"return cap(s)", "return bounds(s,s)", "return len(s[:cap(s)])"} {
		dir := setup(t)
		write(t, dir, "main.go", `package main
func bounds(x,y []int)int{return len(x)+cap(y)}
func inspect(s []int)int{`+use+`}
func forward(s []int)int{return inspect(s)}
func main(){var v []int;v=append(v,3);if forward(v)>0{println("ok")}}`)
		if out, err := build(t, dir); err != nil {
			t.Fatalf("ordinary: %v %s", err, out)
		}
		if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "slice capacity depends on inlining") {
			t.Fatalf("missing rejection: %v %s", err, out)
		}
	}
}

// The scheduler may run a helper with a private allocation on a compute
// thread. No backing pointer is transferred through the scalar channel.
func TestSizedSliceWorker(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "slices"
func transform(s []int)int{
	a:=make([]int,len(s))
	for i,v:=range s{p:=&a[i];*p=v+1}
	b:=slices.Clone(a)
	slices.Reverse(b)
	if len(b)!=256||b[255]!=1||b[0]!=256{return -1}
	return b[2]
}
func worker(c chan int){
	var a [256]int
	for i:=range a{a[i]=i}
	total:=0
	for range 200{total+=transform(a[:])}
	c<-total
}
func main(){
	c:=make(chan int)
	go worker(c)
	go worker(c)
	x:= <-c
	y:= <-c
	if x==200*254&&y==x{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestLargeSlice(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type data []byte
func full()bool{
    s:=make([]byte,1<<20)
    s[0]=3
    s[1<<20-1]=7
    s=append(s,9)
    return s[0]==3&&s[1<<20-1]==7&&s[1<<20]==9&&len(s)==1<<20+1
}
func partial()bool{
    q:=make(data,0,65537)
    if q==nil||len(q)!=0||cap(q)!=65537{return false}
    q=append(q,3)
    if len(q)!=1||q[0]!=3||cap(q)!=65537{return false}
    for i:=range 4{
        b:=make([]int32,1,16385)
        if cap(b)!=16385||len(b)!=1||b[0]!=0{return false}
        b[0]=int32(i+1)
        if i==1{continue}
        if b[0]!=int32(i+1){return false}
    }
    return true
}
func main(){if full()&&partial(){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestLargeSliceReject(t *testing.T) {
	for _, code := range []string{
		"s:=make([]byte,65537);p:=&s[0];s=append(s,1);_=*p",
		"s:=make([]byte,2,65537);s[2]=3",
		"s:=make([]byte,0,65537);s[0]=1",
		"s:=make([]byte,65537);s=s[1:];_=len(s)",
	} {
		t.Run(code, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc main(){"+code+"}")
			rejectTable(t, dir)
		})
	}
}

func TestVariableSlice(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
//go:noinline
func Verify(n,capacity int)bool{
 if n<0||n>capacity||capacity>8193{return false}
 a:=make([]int,n,capacity)
 b:=make([]byte,n)
 c:=make([]uint32,0,capacity)
 if a==nil||b==nil||c==nil||len(a)!=n||cap(a)!=capacity||len(b)!=n||cap(b)!=n||len(c)!=0||cap(c)!=capacity{return false}
 for i,x:=range a{
  if x!=0{return false}
  a[i]=42
 }
 a=append(a,7)
 if len(a)!=n+1{return false}
 for i,v:=range a{
  if i==n&&v!=7||i!=n&&v!=42{return false}
 }
 return true
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func fixed(n int)bool{
 if n<2||n>64{return false}
 b:=make([]byte,n,64)
 b[1]=1
 a:=make([]byte,2,n)
 a[0]=1
 return b[1]==a[0]&&cap(a)==n
}
func main(){
 for i:=range 65{
  b:=make([]byte,i)
  if len(b)!=i||!leaf.Verify(i,64)||!leaf.Verify(i,i){return}
 }
 if fixed(2)&&fixed(64)&&leaf.Verify(8193,8193)&&leaf.Verify(0,8193)&&!leaf.Verify(-1,2)&&!leaf.Verify(2,1){println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestVariableSliceReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"negative", "if n<=8{a:=make([]int,n);_=a}"},
		{"unbounded", "if n>=0{a:=make([]int,n);_=a}"},
		{"product", "if n>=0&&n<1<<47{a:=make([]uint64,n);_=a}"},
		{"unordered", "if n>=0&&n<=8&&m>=0&&m<=8{a:=make([]byte,n,m);_=a}"},
		{"reversed", "if m>=0&&m<=n&&n<=8{a:=make([]byte,n,m);_=a}"},
		{"branch", "if n<0{return};if n>8{println(n)};a:=make([]byte,n);_=a"},
		{"changed", "if n>=0&&n<=8{n--;a:=make([]byte,n);_=a}"},
		{"alias", "if n>=0&&n<=8{p:=&n;*p=9;a:=make([]byte,n);_=a}"},
		{"old view", "if n>=0&&n<=8{a:=make([]byte,n);v:=a[:];a=append(a,1);println(len(v))}"},
		{"bad cap", "if n>=0&&n<=8{a:=make([]byte,n,7);_=a}"},
		{"short", "if n>=0&&n<=8{a:=make([]byte,1,n);_=a}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
//go:noinline
func f(n,m int){`+tc.body+`}
func main(){f(4,4)}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership", "-gcflags=all=-N -l"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}

// A growing slice can start in a partial span, move into a full one and
// then require a private mapping. A self-append must delay release until
// after the copy. Another owner remains live across both transitions.
func TestSizedSpanGrowth(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func grow(n int)bool{
    if n<8193 || n>131073{return false}
    a:=make([]byte,n)
    b:=make([]byte,n)
    for i:=range a { a[i]=byte(i) }
    for i:=range b { b[i]=byte(i+1) }
    a=append(a,42)
    a=append(a,a...)
    if len(a)!=2*(n+1){return false}
    for i,v:=range a{
        j:=i
        if j>n {j-=n+1}
        if j==n {
            if v!=42{return false}
        } else if v!=byte(j){return false}
    }
    for i,v:=range b {if v!=byte(i+1){return false}}
    return true
}
func worker(c chan int){
    for range 8{
        if !grow(8193)||!grow(16384)||!grow(16385)||!grow(32769)||!grow(65535)||!grow(65536)||!grow(65537)||!grow(131071)||!grow(131072)||!grow(131073){c<-0;return}
    }
    c<-1
}
func main(){
    c:=make(chan int)
    go worker(c)
    go worker(c)
    x:= <-c
    y:= <-c
    if x+y==2{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// A strict bound on a growing slice is a lower bound on its future
// length. The reverse comparison must not transfer to a shorter slice.
func TestGrowingIndex(t *testing.T) {
	dir := setup(t)
	const start = `package main
//go:noinline
func read(i int)int{
    var b []byte
    b=append(b,42)
`
	const end = `
    return 0
}
func main(){if read(0)==42&&read(-1)==0&&read(1)==0{println("ok")}}`
	write(t, dir, "main.go", start+`
    if i>=0&&i<len(b){
        b=append(b,7)
        return int(b[i])
    }`+end)
	checkProfiles(t, dir, "ok\n")
	for _, tc := range []struct{ name, body string }{
		{"shrink", "if i>=0&&i<len(b){b=b[:0];return int(b[i])}"},
		{"loop", "if i>=0&&i<len(b){for range 2{println(b[i]);b=b[:0]}}"},
		{"negative", "if i<len(b){return int(b[i])}"},
		{"inclusive", "if i>=0&&i<=len(b){return int(b[i])}"},
		{"changed", "if i>=0&&i<len(b){i++;return int(b[i])}"},
		{"other", "a:=make([]byte,0);if i>=0&&i<len(b){return int(a[i])}"},
		{"upper", "a:=make([]byte,1);if len(b)<=len(a){b=append(b,1);for j:=range b{println(a[j])}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", start+tc.body+end)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership", "-gcflags=all=-N -l"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want ownership rejection: %v %s", err, out)
			}
		})
	}
}

func TestSavedAllocationSize(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func verify(k int)bool{
 if k<0||k>100{return false}
 for i:=range 4{
  n:=k+i
  m:=3-i
  a:=make([]uint32,n)
  b:=make([]int,m)
  if len(a)!=k+i||len(b)!=3-i{return false}
 }
 return true
}
func main(){if verify(0)&&verify(100){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestClampedSliceCount(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func check(src []byte)bool{
	n:=3*min(len(src),8)+min(len(src),5)
	b:=make([]byte,0,n)
	dst:=make([]byte,n)
	return len(dst)==n&&len(b)==0&&cap(b)==n&&cap(dst)==n
}
func main(){
	var src []byte
	for i:=range 33{
		if !check(src){return}
		src=append(src,byte(i))
	}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestClampedSliceCountReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"negative", `n:=2*min(len(s),-1)`},
		{"subtract", `if k<0||k>4{return};n:=3-k`},
		{"add_before_clamp", `n:=min(max(k,0)+1,8)`},
		{"clamp_overflow", `n:=min(max(k,0),1<<62)+(1<<62)`},
		{"sum_overflow", `if k<0{return};n:=k+1`},
		{"stale", `n:=k+1;k=0;if k<0||k>10{return}`},
		{"signed", `n:=2*min(len(s),k,16)`},
		{"overflow", `n:=2*min(len(s),1<<62)`},
		{"size", `n:=2*min(len(s),1<<48)`},
		{"multiply_first", `n:=min(2*k,64)`},
		{"wide", `n:=3*min(len(s),1<<44)*16`},
		{"changed", `n:=2*min(len(s),16);n=k`},
		{"aliased", `n:=2*min(len(s),16);p:=&n;*p=k`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func run(s []byte,k int){`+tc.body+`;b:=make([]byte,0,n);println(cap(b))}
func main(){run(nil,-1)}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestClampedCount(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func check(n int) int {
 k:=min(64,max(n,0))
 a:=make([]byte,0,k)
 return cap(a)
}
func main(){
 if check(-1<<63)==0&&check(0)==0&&check(31)==31&&check(1<<63-1)==64{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}
