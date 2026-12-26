// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const viewChainLeaf = `package leaf
//go:noinline
func New()[]int{return make([]int,8,9000)}
func Tail(a []int)[]int{return a[1:]}
func Pair(a []int)[]int{return a[1:3:3]}
func Fill(a,b []int){if len(a)>0{a[0]=7};if len(b)>0{b[0]=42}}
`

func TestViewChain(t *testing.T) {
	for _, tc := range []struct{ name, start, end string }{
		{"array", "var data [8]int;s:=data[:]", "return data[3]==7&&data[5]==42"},
		{"stack", "s:=make([]int,8)", "return true"},
		{"factory", "s:=leaf.New();if len(s)!=8{return false}", "s=append(s,c...);return len(s)==10&&s[8]==7"},
		{"grown", "var s []int;s=append(s,0,0,0,0,0,0,0,0)", "s=append(s,c...);return len(s)==10&&s[8]==7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", viewChainLeaf)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run()bool{
 `+tc.start+`
 a:=s[1:7:7]
 b:=leaf.Tail(a)
 alias:=b
 c:=leaf.Pair(alias)
 d:=a[4:6:6]
 leaf.Fill(c,d)
 if len(b)!=5||len(c)!=2||s[3]!=7||s[5]!=42{return false}
 `+tc.end+`
}
func main(){if run(){println("ok")}}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestViewChainReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"growth", "s=append(s,1);println(len(c))"},
		{"backedge", "for range 2{println(len(c));s=append(s,1)}"},
		{"branch", "if flag{s=append(s,1)};println(len(c))"},
		{"range", "for _,v:=range c{s=append(s,v)}"},
		{"deferred", "defer read(c);s=append(s,1)"},
		{"capture", "f:=func(){read(c)};s=append(s,1);f()"},
		{"overlap", "d:=s[2:3:3];leaf.Fill(c,d)"},
		{"parent", "leaf.Fill(a,c)"},
		{"too short", "d:=leaf.Pair(c);println(len(d))"},
		{"rebind", "a=s[:];read(c)"},
		{"move", "c=append(c,1);read(c)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", viewChainLeaf)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func read(a []int){}
func run(flag bool){
 var s []int
 s=append(s,0,0,0,0)
 a:=s[:4:4]
 b:=leaf.Tail(a)
 c:=leaf.Pair(b)
 `+tc.body+`
}
func main(){run(true)}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}

func TestViewElementLoan(t *testing.T) {
	for _, tc := range []struct{ name, start string }{
		{"local", "s:=make([]int,8)"},
		{"array", "var data [8]int;s:=data[:]"},
		{"grown", "var s []int;s=append(s,0,0,0,0,0,0,0,0)"},
		{"factory", "s:=leaf.New();if len(s)!=8{return}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", viewChainLeaf)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func pair(x,y *int){*x=7;*y=42}
func main(){
 `+tc.start+`
 a:=s[1:7:7]
 b:=leaf.Tail(a)
 c:=leaf.Pair(b)
 p:=&s[4]
 q:=&c[0]
 b[0]=1
 pair(p,q)
 if s[2]==1&&s[3]==42&&s[4]==7{println("ok")}
}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestViewElementLoanReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"write through view", "p:=&s[3];c[0]++;use(p)"},
		{"write through owner", "p:=&c[0];s[3]++;use(p)"},
		{"sibling", "p:=&c[0];a[2]++;use(p)"},
		{"shared read", "p:=&s[3];c[0]=1;println(*p)"},
		{"two loans", "p:=&s[3];q:=&c[0];use(p);use(q)"},
		{"dynamic", "p:=&c[i];s[3]=1;use(p)"},
		{"backedge", "p:=&c[0];for range 2{use(p);a[2]++}"},
		{"growth", "p:=&c[0];s=append(s,1);use(p)"},
		{"clear", "p:=&s[3];clear(c);use(p)"},
		{"branch", "p:=&s[3];if i>0{c[0]++};use(p)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", viewChainLeaf)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func use(p *int){*p++}
func run(i int){
 s:=make([]int,8)
 a:=s[1:7:7]
 b:=leaf.Tail(a)
 c:=leaf.Pair(b)
 if i<0||i>=2{return}
 `+tc.body+`
}
func main(){run(0)}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}
