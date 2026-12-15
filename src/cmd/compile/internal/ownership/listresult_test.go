// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"math"
	"strings"
	"testing"
)

func TestStringListResult(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Pair(s string) []string {
	a:=make([]string,3)
	a[0]=s
	if len(s)>1{a[1]=s[1:]}
	return a[:2]
}
func Relay(s string) []string {
	a:=Pair(s)
	return a
}
func Empty(s string) []string {return nil}
`)
	write(t, dir, "main.go", `package main
import("example.org/check/leaf";"strconv";"strings")
func main(){
	s:=strconv.Itoa(123)
	a:=leaf.Relay(s)
	if len(a)!=2 || cap(a)!=3{return}
	b:=a[:]
	for i:=range 100{t:=strconv.Itoa(i);if len(t)==0{return}}
	row:=strings.Join(b,"-")
	e:=leaf.Empty(s)
	if e==nil{println(row)}
}`)
	checkProfiles(t, dir, "123-23\n")
}

func TestRejectStringListResult(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"literal", "return []string{s}"},
		{"borrowed header", "a:=[]string{s};return a"},
		{"borrowed input", "a:=make([]string,1);a[0]=other;return a"},
		{"borrowed view", "a:=make([]string,1);a[0]=other[:];return a"},
		{"temporary", "a:=make([]string,1);a[0]=s+other;return a"},
		{"source reassignment", "s=other;a:=make([]string,1);a[0]=s;return a"},
		{"shift", "a:=make([]string,3);return a[1:]"},
		{"clipped", "a:=make([]string,3);return a[:1:2]"},
		{"unchecked prefix", "a:=make([]string,3);return a[:i]"},
		{"unchecked length", "a:=make([]string,i);return a"},
		{"unchecked store", "a:=make([]string,3);a[i]=s;return a"},
		{"write alias", "a:=make([]string,1);b:=a;b[0]=s;return a"},
		{"forward other source", "a:=wrap(other);return a"},
		{"forward local", "x:=s+other;a:=wrap(x);return a"},
		{"grow exact", "a:=make([]string,1);a=append(a,s);return a"},
		{"grow caller", "a:=wrap(s);a=append(a,s);return a"},
		{"overwrite result", "a:=wrap(s);a[0]=s;return a"},
		{"unbound result", "wrap(s);return nil"},
		{"captured result", "a:=wrap(s);f:=func(){println(len(a))};f();return a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func wrap(s string)[]string{a:=make([]string,1);a[0]=s;return a}
func f(s,other string,i int)[]string{`+tc.body+`}
func main(){a:=f("abc","xyz",1);println(len(a))}
`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected rejection: %v %s", err, out)
			}
		})
	}
}

func TestStringListSplit(t *testing.T) {
	var src strings.Builder
	src.WriteString(`package main
import "strings"
func check(s,sep string, n int, after bool, count,size int, want string) bool {
	if after {
		a:=strings.SplitAfterN(s,sep,n)
		text:=strings.Join(a,"\x00|")
		return (a==nil)==(n==0) && len(a)==count && cap(a)==size && text==want
	}
	b:=strings.SplitN(s,sep,n)
	text:=strings.Join(b,"\x00|")
	return (b==nil)==(n==0) && len(b)==count && cap(b)==size && text==want
}
func main(){
`)
	for _, tc := range [][2]string{
		{"", ""}, {"", "a"}, {"a", ""}, {"a", "a"}, {"abc", "bc"}, {"abc", "absent"}, {"a,b,,", ","},
		{"\xff\x80a\xed\xa0\x80", ""}, {"🙂é界", ""}, {"\xc3\xa9", "\xa9"}, {"foo\x00x", "\x00"},
		{"ababa", "aba"}, {"aaabaaa", "aa"}, {"\xff\x00\xff", "\xff"}, {strings.Repeat("abc", 30), "abcabc"},
	} {
		s, sep := tc[0], tc[1]
		for _, n := range []int{math.MinInt, -1, 0, 1, 2, 4, math.MaxInt} {
			for _, after := range []bool{false, true} {
				parts := strings.SplitN(s, sep, n)
				if after {
					parts = strings.SplitAfterN(s, sep, n)
				}
				fmt.Fprintf(&src, "if !check(%q,%q,%d,%t,%d,%d,%q){return}\n", s, sep, n, after, len(parts), cap(parts), strings.Join(parts, "\x00|"))
			}
		}
	}
	src.WriteString(`
	b:=[]byte{97,44,98,44,99}
	s:=string(b)
	a:=strings.Split(s,",")
	c:=strings.SplitAfter(s,",")
	b[0]=0
	for i:=range 200 {tmp:=strings.Split("foo.bar",".");if len(tmp)!=2 || i<0{return}}
	left:=strings.Join(a,"-")
	right:=strings.Join(c,"-")
	if left=="a-b-c" && right=="a,-b,-c" {println("ok")}
}`)
	dir := setup(t)
	write(t, dir, "main.go", src.String())
	checkProfiles(t, dir, "ok\n")
}

func TestStringListFields(t *testing.T) {
	var src strings.Builder
	src.WriteString(`package main
import "strings"
func check(s,want string,n int)bool{
	a:=strings.Fields(s)
	text:=strings.Join(a,"\x00|")
	return a!=nil && len(a)==n && cap(a)==n && text==want
}
func main(){
`)
	for _, s := range []string{"", "\r\n\t\v\f ", "one", "  one two  ", "a b c", "\u2003a\u00a0b\u2029c", "\xff \xe2\x80", "\x85\u0085\ufffd", "\x00 x \xff\x00", strings.Repeat("x ", 300)} {
		fields := strings.Fields(s)
		fmt.Fprintf(&src, "if !check(%q,%q,%d){return}\n", s, strings.Join(fields, "\x00|"), len(fields))
	}
	src.WriteString("println(\"ok\")\n}")
	dir := setup(t)
	write(t, dir, "main.go", src.String())
	checkProfiles(t, dir, "ok\n")
}
