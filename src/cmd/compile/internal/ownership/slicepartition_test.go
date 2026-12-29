// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const partitionProgram = `package main
import "example.org/check/leaf"
func run(s []int,i int){
	if i>=0 && i<=len(s) {
`

const partitionConsumer = `package leaf
func Both(a,b []int){
	for i:=range a{a[i]+=2}
	for i:=range b{b[i]+=3}
}
func Reverse(a,b []int){Both(b,a)}
func Three(a,b,c []int){Both(a,b);for i:=range c{c[i]++}}
`

func TestSlicePartition(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"call", `leaf.Both(s[:i:i],s[i:])`},
		{"saved", `left:=s[:i:i];right:=s[i:];leaf.Both(left,right)`},
		{"reversed", `left:=s[:i:i];leaf.Reverse(s[i:],left)`},
		{"local", `k:=len(s)/2;leaf.Both(s[:k:k],s[k:])`},
		{"saved_midpoint", `k:=len(s)/2;left:=s[:k:k];right:=s[k:];leaf.Both(left,right)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", partitionConsumer)
			cut := "i"
			if strings.Contains(tc.body, "len(s)/2") {
				cut = "len(s)/2"
			}
			write(t, dir, "main.go", partitionProgram+tc.body+`}}
func main(){
	var empty []int
	run(empty,0)
	for i:=range 34{
		s:=make([]int,33,82)
		run(s,i)
		for j:=range s{
			if j<`+cut+`{if s[j]!=2{return}}else if s[j]!=3{return}
		}
	}
	println("ok")
}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestSlicePartitionReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"capacity", `leaf.Both(s[:i],s[i:])`},
		{"excess", `leaf.Both(s[:i:len(s)],s[i:])`},
		{"two_prefixes", `leaf.Both(s[:i:i],s[:i:i])`},
		{"two_suffixes", `leaf.Both(s[i:],s[i:])`},
		{"third", `leaf.Three(s[:i:i],s[i:],s)`},
		{"changed", `left:=s[:i:i];i=0;leaf.Both(left,s[i:])`},
		{"parallel", `left:=s[:i:i];i,_=0,i;leaf.Both(left,s[i:])`},
		{"changed_header", `right:=s[i:];s=s[i:];if i<=len(s){leaf.Both(s[:i:i],right)}`},
		{"other_header", `a:=s[i:];if i<=len(a){leaf.Both(a[:i:i],s[i:])}`},
		{"other_cut", `j:=len(s)/2;leaf.Both(s[:i:i],s[j:])`},
		{"expired_order", `j:=len(s)/2;if i<=j{leaf.Both(s[:i:i],s[j:])};leaf.Both(s[:i:i],s[j:])`},
		{"other_branch", `j:=len(s)/2;if i<=j{leaf.Both(s[:i:i],s[j:])}else{leaf.Both(s[:i:i],s[j:])}`},
		{"reversed_order", `j:=len(s)/2;if j<=i{leaf.Both(s[:i:i],s[j:])}`},
		{"wide_middle", `j:=len(s);if i<=j&&j<=len(s){leaf.Three(s[:i:i],s[i:j],s[j:])}`},
		{"changed_guard", `j:=len(s)/2;if i<=j{j=0;leaf.Both(s[:i:i],s[j:])}`},
		{"negative", `j:=-i;leaf.Both(s[:j:j],s[j:])`},
		{"zero_divisor", `d:=0;j:=len(s)/d;leaf.Both(s[:j:j],s[j:])`},
		{"outside", `j:=len(s)+1;leaf.Both(s[:j:j],s[j:])`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", partitionConsumer)
			write(t, dir, "main.go", partitionProgram+tc.body+`}}
func main(){s:=make([]int,8);run(s,5)}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("%v: expected ownership rejection, got %v %s", flags, err, out)
				}
			}
		})
	}
}

func TestThreeSlicePartitions(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", partitionConsumer)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func split(s []int,i,j int){
	if 0<=i&&i<=j&&j<=len(s) {
		left:=s[:i:i]
		middle:=s[i:j:j]
		right:=s[j:]
		leaf.Three(left,middle,right)
	}
}
func main(){
	for i:=range 11{for j:=range 11{
		s:=make([]int,8,12)
		split(s,i-1,j-1)
		for k,v:=range s{
			want:=0
			if i>=1&&i<=j&&j<=9{
				want=1
				if k<i-1{want=2}else if k<j-1{want=3}
			}
			if v!=want{return}
		}
	}}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}
