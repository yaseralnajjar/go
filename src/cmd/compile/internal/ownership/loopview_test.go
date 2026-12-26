// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// An iteration may start on the same backing store as its predecessor,
// on a new allocation, or without any allocation at all.
func TestLoopView(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"two saves", "for range 2{a:=s;b:=s[:];s=append(s,s...);show(a);show(b)}", "8 1\n8 1\n16 1\n16 1\n"},
		{"same generation", "for range 3{a:=s;b:=s[:2];c:=s[:1:1];s=append(s,9);s[0]++;b[0]++;show(a);show(c)}", "8 2\n1 2\n9 4\n1 4\n10 6\n1 6\n"},
		{"last use", "for range 2{a:=s;s=append(s,s...);s[0]++;show(a);b:=s;s=append(s,s...);s[0]++;show(b)}", "8 1\n16 2\n32 3\n64 4\n"},
		{"alternating", "for i:=range 3{if i%2==0{a:=s;s=append(s,s...);show(a)}else{b:=s[:1];s=append(s,s...);show(b)};s[0]++}", "8 1\n1 2\n32 3\n"},
		{"nested reader", "for range 2{a:=s;b:=s[:1];v:=b[:];for range 2{s=append(s,s...);s[0]++;show(v)};show(a)}", "1 1\n1 1\n8 1\n1 3\n1 3\n32 3\n"},
		{"early return between saves", "for i:=range 2{a:=s;s=append(s,s...);show(a);if i==1{return};b:=s;s=append(s,9);show(b)}", "8 1\n16 1\n17 1\n"},
		{"return before binding", "for i:=range 3{if i==2{return};v:=s;s=append(s,s...);s[0]++;show(v)}", "8 1\n16 2\n"},
		{"panic before binding", "defer func(){recover()}();for i:=range 3{if i==2{panic(1)};v:=s;s=append(s,s...);s[0]++;show(v)}", "8 1\n16 2\n"},
		{"shared then split", "for range 3{v:=s;s=append(s,9);s[0]++;show(v)}", "8 1\n9 3\n10 4\n"},
		{"repeat growth", "for range 4{v:=s;s=append(s,v...);s[0]++;show(v)}", "8 1\n16 2\n32 3\n64 4\n"},
		{"derived", "for range 3{v:=s[:];w:=v[:2];s=append(s,9);s[0]++;show(w)}", "2 1\n2 3\n2 4\n"},
		{"branch", "for i:=range 5{if i%2==0{v:=s[:1];s=append(s,s...);s[0]++;show(v)}else{s=append(s,9)}}", "1 1\n1 2\n1 3\n"},
		{"continue", "for i:=range 3{v:=s[:];s=append(s,s...);s[0]++;if i==1{continue};show(v)}", "8 1\n32 3\n"},
		{"break", "for i:=range 3{v:=s[:];s=append(s,s...);s[0]++;show(v);if i==1{break}};show(s)", "8 1\n16 2\n32 3\n"},
		{"return", "for i:=range 3{v:=s[:];s=append(s,s...);s[0]++;show(v);if i==1{return}}", "8 1\n16 2\n"},
		{"early growth", "for range 3{s=append(s,s...);v:=s;s=append(s,9);s[0]++;show(v)}", "16 1\n34 3\n70 4\n"},
		{"nested", "for range 2{v:=s;for range 2{s=append(s,s...);s[0]++;show(v)}}", "8 1\n8 1\n32 3\n32 3\n"},
		{"unwind", "defer func(){recover()}();for i:=range 3{v:=s;s=append(s,s...);s[0]++;show(v);if i==1{panic(1)}}", "8 1\n16 2\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
//go:noinline
func show(a []int){if len(a)>0{println(len(a),a[0])}}
func main(){
 var s []int
 s=append(s,1,2,3,4,5,6,7,8)
 `+tc.body+`
}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

// Replacing a slot can invalidate a reader of a previous generation,
// including one that reaches its last use only on a loop backedge.
func TestLoopViewReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"overlap", "for range 2{a:=s;s=append(s,s...);b:=s;s=append(s,s...);show(a);show(b)}"},
		{"derived overlap", "for range 2{a:=s;v:=a[:1];s=append(s,s...);b:=s;s=append(s,s...);show(v);show(b)}"},
		{"later projection", "for range 2{a:=s;s=append(s,s...);b:=s;s=append(s,s...);v:=a[:1];show(v);show(b)}"},
		{"branch overlap", "for i:=range 2{a:=s;if i==1{s=append(s,s...)};b:=s;s=append(s,s...);show(b);show(a)}"},
		{"loop overlap", "for range 2{a:=s;for range 2{b:=s;s=append(s,s...);show(b);show(a)}}"},
		{"outer view", "a:=s;for range 2{b:=s;s=append(s,s...);show(b)};show(a)"},
		{"outer defer", "defer show(s);for range 2{v:=s;s=append(s,s...);show(v)}"},
		{"defer view", "for range 2{v:=s;defer show(v);s=append(s,s...);show(v)}"},
		{"channel escape", "c:=make(chan []int,2);for range 2{v:=s;s=append(s,s...);c<-v}"},
		{"element escape", "for range 2{v:=s;p:=&v[0];s=append(s,s...);*p++}"},
		{"retained closure", "for range 2{v:=s;f:=func(){show(v)};s=append(s,s...);f()}"},
		{"grow view", "for range 2{v:=s;s=append(s,s...);v=append(v,4);show(v)}"},
		{"range source", "for range s{v:=s;s=append(s,s...);show(v)}"},
		{"owner replacement", "for range 2{v:=s;s=append(s,s...);s=nil;show(v)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
//go:noinline
func show(s []int){println(len(s))}
func main(){
 var s []int
 s=append(s,1,2,3,4,5,6,7,8)
 `+tc.body+`
}`)
			rejectProfiles(t, dir)
		})
	}
}
