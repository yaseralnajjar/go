// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

const genericViewLib = `package leaf
func Tail[T ~int|~uint8](s []T, n int) []T {
	if n>=0 && n<=len(s){return s[n:]}
	return s
}
func Window[S ~[]T,T any](s S, lo,hi int) S {
	if lo>=0 && lo<=hi && hi<=len(s){return s[lo:hi]}
	return nil
}
func Trim[S ~[]T,T any](s S, left,right int) S { return Window(s,left,right) }
func Buffer() []int {return make([]int, 6,4096)}
func Pair(s,t []int){ if len(s)>0&&len(t)>0{s[0]=4;t[0]=8} }
`

func TestGenericView(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", genericViewLib)
	write(t, dir, "main.go", `package main
import (
 "example.org/check/leaf"
 "slices"
)
func from[S ~[]E, E any](s S, n int) S {if n>=0 && n<=len(s){return s[n:]};return nil}
func clip[S ~[]T,T any](s S) S { return slices.Clip(s) }
func main(){
 s:=leaf.Buffer()
 t:=leaf.Tail(s,1)
 u:=from(t,2)
 a:=leaf.Trim(u,0,1)
 v:=slices.Clip(a)
 if len(v)!=1 || cap(v)!=1 {return}
 v[0]=9
 if s[3]!=9{return}
 z:=leaf.Window(s,-1,0)
 if z!=nil{return}
 q:=slices.Clip(z)
 if q!=nil{return}
 b:=make([]byte,3,9)
 w:=leaf.Tail(b,1)
 c:=clip(w)
 if len(c)!=2 || cap(c)!=2{return}
 c[1]=7
 if b[2]!=7{return}
 e:=leaf.Tail(b,3)
 f:=slices.Clip(e)
 if f!=nil&&cap(f)==0{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestGenericViewReject(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"wrong source", "func bad[T any](s,t []T) []T {return t}", "v:=bad(s,s);read(v)"},
		{"reassigned", "func bad[T any](s,t []T) []T {s=t;return s}", "v:=bad(s,s);read(v)"},
		{"without bounds", "func bad[T any](s []T,i int) []T{return s[i:]}", "v:=bad(s,2);read(v)"},
		{"mutates source", "func bad[T any](s []T) []T {clear(s);return s}", "v:=bad(s);leaf.Pair(v,s)"},
		{"growth", "", "for range 2{v:=leaf.Tail(s,1);s=append(s,4);read(v)}"},
		{"growth through wrapper", "", "for range 2{v:=leaf.Trim(s,1,3);s=append(s,4);read(v)}"},
		{"exclusive", "", "v:=leaf.Window(s,1,2);leaf.Pair(s,v)"},
		{"exclusive forwarded", "", "v:=leaf.Trim(s,1,2);leaf.Pair(s,v)"},
		{"cannot assume length", "", "v:=leaf.Trim(s,1,2);_=v[0]"},
		{"recursion", "func bad[T any](s []T) []T{return bad(s)}", "v:=bad(s);read(v)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", genericViewLib)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func read([]int){}
`+tc.decl+`
func main(){s:=leaf.Buffer();`+tc.body+`}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected rejection %v: %v %s", flags, err, out)
				}
			}
		})
	}
}

const clipLibrary = `package leaf
import "slices"

func Clip(s []int) []int { return slices.Clip(s) }
func Maybe(s []int, trim bool) []int {
	if trim {return s[:len(s):len(s)]}
	return s
}
func Short(s []int, trim bool) []int {
	if trim {return s[:0]}
	return s
}
func Missing(s []int, trim bool) []int {
	if trim {return nil}
	return s
}
func Spare(s []int) []int { return s[2:3] }
`

func TestClippedExtent(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", clipLibrary)
	write(t, dir, "main.go", `package main
import (
 "example.org/check/leaf"
 "slices"
)
func main(){
	s:=make([]int,2,4)
	c:=slices.Clip(s)
	c[1]=1
	a:=leaf.Clip(c)
	a[1]++
	b:=leaf.Maybe(a,false)
	b[1]++
	if s[1]==3 && cap(b)==2 {println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestClippedExtentReject(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"capacity", "v:=leaf.Clip(s);w:=leaf.Spare(v);_=len(w)"},
		{"conditional capacity", "v:=leaf.Maybe(s,true);w:=leaf.Spare(v);_=len(w)"},
		{"short", "v:=leaf.Short(s,true);_=v[1]"},
		{"absent", "v:=leaf.Missing(s,true);_=v[0]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", clipLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){s:=make([]int,2,4);`+tc.code+`}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected rejection: %v %s", err, out)
			}
		})
	}
}

func TestClipLowering(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "slices"
var calls int
func mark(s []int) []int {calls++;return s[:len(s):len(s)]}
//go:noinline
func keep(s []int) []int {return s[:len(s):len(s)]}
func main(){
	s:=make([]int,2,8)
	a:=slices.Clip(s)
	b:=mark(a)
	c:=keep(b)
	c[1]=7
	if calls==1 && cap(a)==2 && cap(c)==2 && s[1]==7 {println("pass")}
}`)
	app := filepath.Join(dir, "app")
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		if out, err := testenv.Command(t, app).CombinedOutput(); err != nil || string(out) != "pass\n" {
			t.Fatalf("run %v: %v %q", flags, err, out)
		}
		out, err := testenv.Command(t, testenv.GoToolPath(t), "tool", "objdump", "-s", "^main.main$", app).CombinedOutput()
		if err != nil {
			t.Fatal(err)
		}
		asm := string(out)
		if strings.Contains(asm, "CALL slices.Clip[") != (len(flags) > 1) ||
			!strings.Contains(asm, "CALL main.mark(") || !strings.Contains(asm, "CALL main.keep(") {
			t.Fatalf("unexpected calls in %v:\n%s", flags, asm)
		}
	}
}
