// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"strings"
	"testing"
)

// Include an element from the old allocation in the very append that
// can move it. Check the spread operation with the same source and
// destination, a partially overlapping view, and no spare capacity.
func TestAggregateAppend(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type point struct{ x,y int }
//go:noinline
func check(n int)bool{
	var a []point
	for i:=range n{
		a=append(a,point{x:i,y:-i})
		if len(a)>0{a=append(a,a[len(a)-1])}
	}
	a=append(a,a...)
	for i:=range a{
		j:=i/2
		if j>=n{j-=n}
		if a[i].x!=j || a[i].y!=-j{return false}
	}
	if n>=3&&len(a)>=5{
		a=append(a,a[1:5]...)
		if len(a)<4||a[len(a)-1].x!=2{return false}
	}
	return true
}
func main(){
	var b [][2]int
	var z [2]int
	z[1]=42
	b=append(b,z,[2]int{4,5})
	if b[0][1]!=42||b[1][0]!=4{return}
	if check(0)&&check(1)&&check(2)&&check(3)&&check(65536){println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// Compare each capacity change, including the initial small buffer and
// the transition to multi-page mappings, under matching build flags.
func TestAggregateAppendWidths(t *testing.T) {
	for _, width := range []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 12, 15, 16, 17, 24, 31, 32, 33, 63, 64, 65, 127, 128} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(`package main
type row [%d]byte
func main(){
	var a []row

	for i:=range 8193{
		var r row
		r[0]=byte(i)
		old:=cap(a)
		a=append(a,r)
		if old!=cap(a){
			for j:=range 24{if cap(a)&(1<<uint(j))!=0{print("1")}else{print("0")}}
			println("")
		}
		if len(a)==0||a[len(a)-1][0]!=byte(i){return}
	}
	for i:=range a{
		if a[i][0]!=byte(i){return}
	}
	println("ok")
}`, width))
			for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
				out := compareAppendOutput(t, dir, flags...)
				if !strings.HasSuffix(out, "ok\n") || strings.Count(out, "\n") < 5 {
					t.Fatalf("%v: unexpected trace %q", flags, out)
				}
			}
		})
	}
}

// The clone crosses a function boundary with only its public capacity.
// Check the remainders of the size classes as well as independent writes.
func TestAggregateClone(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "slices"
type record struct{a,b,c uint32}
func check(s []record)bool{
	a:=make([]record,len(s))
	for i:=range s {a[i]=s[i]}
	b:=slices.Clone(a)
	if a==nil||b==nil||len(b)!=len(s){return false}
	for i:=range 24{if cap(b)&(1<<uint(i))!=0{print("1")}else{print("0")}}
	println("")
	clear(a)
	b=append(b,b...)
	for i:=range s{
		if s[i].a!=uint32(i+1)||a[i].a!=0{return false}
	}
	for i:=range b{
		j:=i
		if j>=len(s){j-=len(s)}
		if b[i].a!=uint32(j+1)||b[i].c!=42{return false}
	}
	return len(b)==2*len(s)
}
func main(){
	var src []record
	if !check(src){return}
	for i:=range 65537{
		src=append(src,record{a:uint32(i+1),c:42})
		if i<64||i==1024||i==3001||i==65536{
			if !check(src){return}
		}
	}
	println("ok")
}`)
	for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
		if out := compareAppendOutput(t, dir, flags...); !strings.HasSuffix(out, "ok\n") || strings.Count(out, "\n") != 69 {
			t.Fatalf("%v: unexpected clone output %q", flags, out)
		}
	}
}

func TestAggregateSliceRejections(t *testing.T) {
	for _, tc := range []struct{ name, decl, body, want string }{
		{"empty payload", "", "var a []struct{}; a=append(a,struct{}{})", "append requires a local owner"},
		{"large payload", "", "var a [][129]byte; var x [129]byte; a=append(a,x)", "append requires a local owner"},
		{"pointer field", "", "type row struct{p *int}; var a []row; a=append(a,row{new(int)})", "unsupported local type"},
		{"repeated view", "", "var r record; a:=input(); for range 2{v:=a[:]; a=append(a,r); if len(v)>0{_=v[0].x}}", "cannot prove the slice view ends before growth"},
		{"field after growth", "", "var r record; a:=input(); if len(a)>0{p:=&a[0].x; a=append(a,r); *p=1}", "pointer binding requires a fresh owner"},
		{"field through view", "", "var r record; a:=input(); v:=a[:]; if len(v)>0{p:=&v[0].x; a=append(a,r); *p=1}", "pointer binding requires a fresh owner"},
		{"oversized factory", "func large()[][129]byte{return make([][129]byte,2)}", "b:=large(); _=len(b)", "cannot return a slice borrow"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type record struct{x,y,z int32}
func input()[]record{return make([]record,1024)}
`+tc.decl+`
func main(){`+tc.body+`}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				out, err := build(t, dir, flags...)
				if err == nil || !strings.Contains(out, "ownership: "+tc.want) || strings.Contains(out, "internal compiler error") {
					t.Fatalf("%v: expected rejection: %v %s", flags, err, out)
				}
			}
		})
	}
}
