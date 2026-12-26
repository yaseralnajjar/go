// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestOwnedSliceLiteral(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type values []int
type row struct{ n int; data [2]int }
func next(n *int)int{*n++;return *n}
func main(){
 x:=2
 a:=values{5:next(&x),1:next(&x),next(&x)}
 b:=values{5:3,1:4,5}
 if len(a)!=6||cap(a)!=6||a[0]!=0||a[1]!=4||a[2]!=5||a[5]!=3||x!=5{return}
 a[1]=8
 if b[1]!=4{return}
 rows:=[]row{{data:[2]int{next(&x),2}},3:{n:next(&x)}}
 if rows[0].data[0]!=6||rows[1].n!=0||rows[3].n!=7{return}
 for i:=range 1000{
  s:=[]byte{byte(i),5:12}
  s[0]++
  if s[0]!=byte(i+1)||s[5]!=12{return}
 }
 println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestSliceLiteralGrowth(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func main(){
 for round:=range 3 {
  s:=[]int{1,2,3}
  for i:=range 20000{
   c:=cap(s)
   s=append(s,i)
   if c!=cap(s){if round==0{print("x")}else{print("y")}}
  }
  if len(s)!=20003||s[0]!=1||s[2]!=3||s[20002]!=19999{return}
 }
 println("ok")
}`)
	for _, flags := range [][]string{nil, {"-gcflags=all=-l"}, {"-gcflags=all=-N -l"}} {
		if out := compareAppendOutput(t, dir, flags...); !strings.HasSuffix(out, "ok\n") {
			t.Fatalf("bad growth: %q", out)
		}
	}
}

func TestSliceLiteralReject(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"alias across append", "s:=[]int{1};p:=&s[0];s=append(s,2);*p=3"},
		{"replace", "s:=[]int{1};s=[]int{2};read(s)"},
		{"deferred growth", "s:=[]int{1};defer read(s);for range s{s=append(s,2)}"},
		{"moved input", "p:=new(int);q:=p;s:=[]int{*p};*q=4;read(s)"},
		{"outside sparse", "s:=[]int{2:1};_=s[3]"},
		{"oversize", "s:=[]byte{65536:1};_=len(s)"},
		{"pointer literal after move", "p:=new(int);s:=[]*int{p};_=*s[0];_=*p"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc read(s []int){}\nfunc main(){"+tc.src+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}
