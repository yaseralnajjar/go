// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestMoveLength(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func rotate(src []byte) int {
	n:=len(src)+1
	if n<1||n>32{return -1}
	a:=make([]int,n,32)
	b:=make([]int,n)
	c:=make([]int,n)
	a[0]=1
	b[0]=2
	c[0]=3
	for _,x:=range src{
		if x&1!=0{a,b,c=b,c,a}else{a,c=c,a}
		for i,v:=range src{a[i+1]=a[i]+int(v)}
	}
	return a[len(src)]
}
func main(){println(rotate(nil),rotate([]byte{1}),rotate([]byte{2,1,3}))}`)
	checkProfiles(t, dir, "1 3 7\n")
}

func TestMoveLengthReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"short branch", "if flag {a,b=b,a};a[len(src)]++"},
		{"backedge", "for range 2 {a[len(src)]++;a,b=b,a}"},
		{"rotation", "for range 3 {a[len(src)]++;a,c,b=c,b,a}"},
		{"short view", "c=c[1:];a,c=c,a;a[len(src)]++"},
		{"reassigned count", "if n=1;flag {d:=make([]int,n);a,d=d,a};a[len(src)]++"},
		{"lost capacity", "a,c=c,a;clear(a[:32])"},
		{"loop capacity", "for range 2 {clear(a[:32]);a,c=c,a}"},
		{"empty", "var d []int;a,d=d,a;a[len(src)]++"},
		{"past end", "a,c=c,a;for i:=range src{a[i+2]++}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func check(src []byte,flag bool){
	n:=len(src)+1
	if n<1||n>32{return}
	a:=make([]int,n,32)
	b:=make([]int,1)
	c:=make([]int,n)
	clear(a)
	clear(b)
	clear(c)
	`+tc.body+`
}
func main(){check([]byte{1,2},true)}`)
			rejectProfiles(t, dir)
		})
	}
}
