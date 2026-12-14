// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestSlicePrefix(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func stack(n int)bool{
	s:=make([]int,0,16)
	for i:=range n{s=append(s,i)}
	c:=cap(s)
	for len(s)>0{
		if s[len(s)-1]!=len(s)-1{return false}
		s=s[:len(s)-1]
	}
	if len(s)!=0 || cap(s)!=c{return false}
	s=append(s,1,2,3)
	s=s[:2]
	s=s[0:1]
	s=append(s,4)
	if s[1]!=4{return false}
	s=s[:0]
	if len(s)!=0{return false}
	s=append(s,5)
	return s[0]==5
}
func other(n int)bool{
	var s []int
	for i:=range n {s=append(s,i)}
	if len(s)==0{return false}
	t:=make([]int,3)
	for len(t)>0{t=t[:len(t)-1]}
	if s[len(s)-1]!=n-1{return false}
	s=s[:len(s)-1]
	return len(s)==n-1
}
func main(){if stack(0)&&stack(3)&&stack(1<<17)&&other(16){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestSlicePrefixReject(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"short", "s=s[:len(s)-3]"},
		{"stale", "s=s[:0];_=s[0]"},
		{"branch", "if flag{s=s[:0]};_=s[0]"},
		{"guard", "if len(s)>0{if flag{s=s[:0]};_=s[0]}"},
		{"after guard", "if len(s)>0{s=s[:0]};_=s[0]"},
		{"backedge", "for range 2{_=s[0];s=s[:0]}"},
		{"loop condition", "for s[0]==0{s=s[:0]}"},
		{"range", "for i:=range s{s=s[:0];_=s[i]}"},
		{"integer range", "for i:=range len(s){s=s[:0];_=s[i]}"},
		{"nested", "for len(s)>0{for flag{s=s[:0]};_=s[len(s)-1]}"},
		{"continue", "for range 2{if flag{s=s[:0];continue};_=s[0]}"},
		{"switch", "switch flag{case true:s=s[:0]};_=s[0]"},
		{"different", "v:=make([]int,5);s=s[:len(v)-1]"},
		{"wrong width", "s=s[:uint8(len(s))-3]"},
		{"surviving arm", "if len(s)==0{return}else{s=s[:0]};_=s[0]"},
		{"double", "for len(s)>0{s=s[:len(s)-1];s=s[:len(s)-1]}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc run(flag bool){s:=make([]int,2);"+tc.code+"}\nfunc main(){run(true)}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected rejection: %v %s", err, out)
			}
		})
	}
}
