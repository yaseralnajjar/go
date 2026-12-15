// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestImmutableIndex(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"tuple", `i,j:=0,1;p:=s[i];s[j]=cell(4);add(p);if *s[0]!=2{return}`},
		{"copy", `i:=1;j:=i;k:=j;p:=s[k];s[0]=cell(4);add(p);if *s[1]!=3{return}`},
		{"array_read", `a:=[2]*int{cell(1)};i:=0;if *a[i]!=1{return}`},
		{"array_init", `a:=[2]*int{cell(1)};i:=1;a[i]=cell(2);if *a[0]+*a[i]!=3{return}`},
		{"matrix", `var a [2][2]*int;i,j:=0,1;a[i][j]=cell(3);a[j][i]=cell(4);p:=a[i][j];add(p);if *p+*a[j][i]!=8{return}`},
		{"field", `type pair struct{data [2]*int};var a pair;i,j:=0,1;a.data[i]=cell(3);a.data[j]=cell(4);p:=a.data[i];add(p);if *p+*a.data[j]!=8{return}`},
		{"subtree", `type node struct{data *int; child [2]*node};i,j:=0,1;a:=new(node);a.child[i]=&node{data:cell(3)};a.child[j]=&node{data:cell(4)};p:=a.child[i];add(p.data);if *p.data+*a.child[j].data!=8{return}`},
		{"slice", `v:=make([]int,2);i:=1;q:=&v[i];v[0]=3;*q=4;if v[1]+v[0]!=7{return}`},
		{"array", `v:=new([2]int);i:=0;j:=1;q:=&v[i];v[j]=3;*q=4;if v[0]+v[1]!=7{return}`},
		{"typed", `type index uint8;i:=index(1);p:=s[i];s[0]=cell(9);add(p);if *p!=3{return}`},
		{"branch", `i:=0;j:=1;p:=s[i];if *p==1{s[j]=cell(10)};add(p);if *p!=2{return}`},
		{"loop", `i:=1;p:=s[i];for k:=range 8{s[0]=cell(k);add(p)};if *p!=10{return}`},
		{"call", `i:=0;j:=1;both(s[i],s[j]);if *s[i]!=3{return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", sliceLoanProgram+tc.body+`;println("ok")}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestImmutableIndexReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"tuple_alias", `i,j:=1,1;p:=s[i];s[j]=cell(3);add(p)`},
		{"tuple_write", `i,j:=0,1;p:=s[i];j=0;s[j]=cell(3);add(p)`},
		{"copy_write", `i:=1;i=0;j:=i;p:=s[0];s[j]=cell(3);add(p)`},
		{"matrix_moved", `var a [2][2]*int;i,j:=0,1;a[i][j]=cell(3);p:=a[i][j];q:=a[0][1];add(p);add(q)`},
		{"field_moved", `type pair struct{data [2]*int};var a pair;i,j:=1,1;a.data[i]=cell(3);p:=a.data[i];q:=a.data[j];add(p);add(q)`},
		{"subtree_moved", `type node struct{data *int; child [2]*node};i,j:=0,0;a:=new(node);a.child[i]=&node{data:cell(3)};p:=a.child[i];q:=a.child[j];add(p.data);add(q.data)`},
		{"overlap", `i:=1;j:=1;p:=s[i];s[j]=cell(3);add(p)`},
		{"write", `i:=0;j:=1;p:=s[i];j=0;s[j]=cell(3);add(p)`},
		{"parallel", `i:=0;j:=1;p:=s[i];j,i=i,j;s[j]=cell(3);add(p)`},
		{"backedge", `i:=1;p:=s[0];for range 2{s[i]=cell(4);i=0;add(p)}`},
		{"alias", `i:=0;p:=s[1];add(&i);s[i]=cell(3);add(p)`},
		{"capture", `i:=0;p:=s[1];func(){i++}();s[i]=cell(3);add(p)`},
		{"range", `i:=1;p:=s[0];for i=range 2{s[i]=cell(3);add(p)}`},
		{"bounds", `i:=2;p:=s[i];add(p)`},
		{"wide", `i:=uint64(1<<63);p:=s[i];add(p)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", sliceLoanProgram+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected rejection %v: %v %s", flags, err, out)
				}
			}
		})
	}
}

func TestMaskedIndex(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func check(x int)bool{
	var b [128]int
	i:=(x&255)>>1
	j:=i
	b[i]=42
	return b[j]==42 && b[(255&x)>>1]==42
}
func main(){
	for x:=range 1024{if !check(x-512){return}}
	if check(-1<<63) && check(1<<63-1){println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}
