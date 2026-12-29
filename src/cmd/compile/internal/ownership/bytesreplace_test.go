// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"fmt"
	"math"
	"strings"
	"testing"
)

// Replacement never borrows the result, even when there are no matches.
// Check both nilness and contents after clearing all three input arrays.
func TestBytesReplace(t *testing.T) {
	dir := setup(t)
	var src strings.Builder
	src.WriteString(`package main
import "bytes"
func check(s,old,repl []byte,n int,want string,empty bool,all string,nilAll bool)bool{
	x:=bytes.Replace(s,old,repl,n)
	y:=bytes.ReplaceAll(s,old,repl)
	clear(s)
	clear(old)
	clear(repl)
	return (x==nil)==empty && (y==nil)==nilAll && string(x)==want && string(y)==all
}
func main(){
`)
	for _, tc := range [][3]string{
		{"", "", ""}, {"", "x", "y"}, {"", "", "x"}, {"a", "", ""},
		{"ababa", "aba", "z"}, {"xxxxx", "xx", ""}, {"aa", "a", "a"},
		{"abc", "d", "f"}, {"abc", "abc", ""}, {"x", "x", "ab"},
		{"éλ🙂", "", "+"}, {"éé", "\xa9", "!"}, {"\xff\xf0\x80\x00", "", "\xff"},
		{strings.Repeat("a", 127) + "b", strings.Repeat("a", 39) + "b", "!"},
		{"01234567", "", strings.Repeat("z", 257)},
	} {
		s, old, repl := []byte(tc[0]), []byte(tc[1]), []byte(tc[2])
		all := bytes.ReplaceAll(s, old, repl)
		for _, n := range []int{math.MinInt, -1, 0, 1, 2, math.MaxInt} {
			want := bytes.Replace(s, old, repl, n)
			fmt.Fprintf(&src, "{s:=[]byte(%q);a:=[]byte(%q);b:=[]byte(%q);if !check(s,a,b,%d,%q,%t,%q,%t){return}}\n", s, old, repl, n, want, want == nil, all, all == nil)
		}
	}
	src.WriteString(`
	s:=[]byte("ababa")
	v:=bytes.ReplaceAll(s,s[:2],s[2:])
	clear(s)
	if string(v)=="abaabaa"{println("ok")}
}`)
	write(t, dir, "main.go", src.String())
	checkProfiles(t, dir, "ok\n")
}

func TestSliceTransferSpread(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/f.go", `package leaf
func Expand(p []byte) []byte {
	var dst []byte
	dst=append(dst,p...)
	dst=append(dst,p...)
	return dst
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func check(p []byte)bool {
	v:=leaf.Expand(p)
	clear(p)
	return string(v)=="xyzxyz"
}
func main(){
	p:=[]byte("xyz")
	if check(p){println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}
