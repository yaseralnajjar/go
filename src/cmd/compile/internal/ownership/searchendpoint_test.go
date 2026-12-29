// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// A failed search produces the endpoint zero. The strict upper bound
// and the lower bound must both survive export and forwarding.
func TestSearchEndpoint(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/search.go", `package leaf
func Last(s string, sep byte) int {
	for i := range len(s) {
		j := len(s)-1-i
		if s[j] == sep { return j }
	}
	return -1
}
func First(p []byte, sep byte) int {
	for i, b := range p { if b == sep { return i } }
	return -1
}
func Tail(s string) int { return len(s)-1 }
`)
	write(t, dir, "bridge/split.go", `package bridge
import "example.org/check/leaf"
func Find(s string) int { return leaf.Last(s, '/') }
func Split(s string) (string, string) {
	i := Find(s)
	return s[:i+1], s[i+1:]
}
`)
	write(t, dir, "main.go", `package main
import (
 "example.org/check/leaf"
 "example.org/check/bridge"
)
func check(s, left, right string, first int) bool {
	a, b := bridge.Split(s)
	p := []byte(s)
	i := leaf.First(p,'/')
	j := leaf.Tail(s)
	return a==left && b==right && len(p[i+1:])==len(p)-first && len(s[:j+1])==len(s)
}
func main(){
	if check("", "", "", 0) && check("abc","","abc",0) && check("/","/","",1) &&
		check("a/b/c", "a/b/", "c", 2) && check("a\xff/\x00", "a\xff/", "\x00", 3) {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRejectSearchEndpoint(t *testing.T) {
	const use = "i:=leaf.Find(s,t);println(s[i+1:])"
	for _, tc := range []struct{ name, body, use string }{
		{"below sentinel", "if len(s)==0{return -2};return len(s)-1", use},
		{"weak upper", "return len(s)", use},
		{"empty underflow", "return len(s)-2", use},
		{"other header", "return len(t)-1", use},
		{"changed header", "return len(s)-1", "i:=leaf.Find(s,t);s=t;println(s[i+1:])"},
		{"changed result", "return len(s)-1", "i:=leaf.Find(s,t);i++;println(s[i+1:])"},
		{"negative low", "return len(s)-1", "i:=leaf.Find(s,t);println(s[i:])"},
		{"positive low", "return len(s)-1", "i:=leaf.Find(s,t);println(s[1:i+1])"},
		{"index", "return len(s)-1", "i:=leaf.Find(s,t);println(s[i])"},
		{"negative reverse", "i:=-1;return len(s)-1-i", use},
		{"long reverse", "for i:=range len(t){return len(s)-1-i};return -1", use},
		{"modified reverse", "for i:=range len(s){i=-1;return len(s)-1-i};return -1", use},
		{"joined reverse", "i:=-1;for j:=range len(s){i=j};return len(s)-1-i", use},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/search.go", "package leaf\n//go:noinline\nfunc Find(s,t string)int{"+tc.body+"}")
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func check(s,t string){`+tc.use+`}
func main(){check("","ab");check("ab","")}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestStaleSearchEndpoint(t *testing.T) {
	const head = "//go:noinline\nfunc Find(s string)int{"
	checkStaleEffect(t, head+"return len(s)-1}", head+"return len(s)-2}",
		`s:="abc";i:=leaf.Find(s);if len(s[i+1:])==0`, "runtime.panicBounds")
}

func TestPathComponents(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "path"
func check(s, left, right, base, ext string, abs bool)bool{
	d,f:=path.Split(s)
	return d==left && f==right && path.Base(s)==base && path.Ext(s)==ext && path.IsAbs(s)==abs
}
func main(){
	if check("","","",".","",false) && check("///","///","","/","",true) &&
		check("a/b///","a/b///","","b","",false) && check("x.txt","","x.txt","x.txt",".txt",false) &&
		check("/a.b/c","/a.b/","c","c","",true) && check("x/\xff.\x00","x/","\xff.\x00","\xff.\x00",".\x00",false) {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}
