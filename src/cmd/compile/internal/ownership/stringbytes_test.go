// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestStringBytes(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func check(s string)bool{
	b:=[]byte(s)
	if b==nil||len(b)!=len(s){return false}
	if len(b)>0{
		x:=b[0]
		b[0]++
		if len(s)==0||s[0]!=x{return false}
	}
	return true
}
func main(){
	b:=[]byte("a\x00\xff")
	s:=string(b)
	b[0]='X'
	c:=[]byte(s)
	if len(c)==3&&c[0]=='a'&&c[1]==0&&c[2]==255&&check(s)&&check("")&&check("Σ🕓"){println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestStringBytesReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"capacity", "println(cap(b))"},
		{"header", "x:=b;println(cap(x))"},
		{"suffix", "x:=b[1:];println(cap(x))"},
		{"bounds", "println(len(b[:4]))"},
		{"borrow", "println(inspect(b))"},
		{"defer", "defer inspect(b)"},
		{"expired", "v:=b[:];b=append(b,0);println(len(v))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func inspect(b []byte)int{return cap(b)}
func run(s string){b:=[]byte(s);`+tc.body+`}
func main(){run("abcd")}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership", "-gcflags=all=-N -l"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}

const byteContract = `package leaf
func Match(a,b []byte)bool{
	if len(a)!=len(b){return false}
	for i,v:=range a{if v!=b[i]{return false}}
	return true
}
func Size(a []byte)int{return cap(a)}
`

func TestStringBytesCalls(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", byteContract)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Same(a,b []byte)bool{return leaf.Match(a,b)}
func Space(a []byte)int{return leaf.Size(a)}`)
	write(t, dir, "main.go", `package main
import("bytes";"example.org/check/mid")
func run(s string)bool{
	b:=[]byte(s)
	prefix:=[]byte("ab")
	want:=[]byte("ab🎈")
	return bytes.HasPrefix(b,prefix)&&bytes.Equal(b,want)&&mid.Same(b,want)
}
func main(){if run("ab🎈"){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
	write(t, dir, "main.go", `package main
import "example.org/check/mid"
func run(s string)int{b:=[]byte(s);return mid.Space(b)}
func main(){println(run("ab"))}`)
	if out, err := build(t, dir); err != nil {
		t.Fatalf("ordinary: %v %s", err, out)
	}
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "cannot observe a capacity") {
		t.Fatalf("want capacity rejection: %v %s", err, out)
	}
}

// The capacity check must see the aliases introduced when the compiler
// splits a record into local variables, even for nested fields.
func TestStringBytesRecordCapacity(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"field", `r:=record{b};println(cap(r.p))`},
		{"nested", `r:=outer{record{b}};println(cap(r.inner.p))`},
		{"call", `r:=record{b};println(spare(r.p))`},
		{"alias", `r:=record{b};p:=r.p;println(cap(p))`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type record struct{p []byte}
type outer struct{inner record}
func spare(b []byte)int{return cap(b)}
func main(){b:=[]byte("abc");`+tc.body+`}`)
			rejectProfilesWith(t, dir, "cannot observe a capacity")
		})
	}
	dir := setup(t)
	write(t, dir, "main.go", `package main
type record struct{p []byte}
func main(){b:=[]byte("abc");r:=record{b};if len(r.p)==3{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestStringBytesSelectedHeader(t *testing.T) {
	const program = `package main
func space(s []byte)int{return cap(s)}
func choose(text string,flag bool){
	a:=[]byte(text)
	b:=[]byte(text)
	`
	const main = `
}
func main(){choose("abc",true);choose("abc",false)}`
	for _, tc := range []struct{ name, body string }{
		{"branch", `var p []byte;if flag{p=a}else{p=b};println(cap(p))`},
		{"call", `var p []byte;if flag{p=a}else{p=b};println(space(p))`},
		{"reassignment", `p:=a;if flag{p=b};println(cap(p))`},
		{"mutated", `var p []byte;if flag{p=a}else{p=b};if len(p)>0{p[0]++};println(cap(p))`},
		{"suffix", `var p []byte;if flag{p=a}else{p=b};q:=p[1:];println(cap(q))`},
		{"reslice", `var p []byte;if flag{p=a}else{p=b};println(len(p[:4]))`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", program+tc.body+main)
			rejectProfilesWith(t, dir, "cannot observe a capacity")
		})
	}
	dir := setup(t)
	write(t, dir, "main.go", program+`
	var p []byte
	if flag{p=a}else{p=b}
	if len(p)>0{p[0]++;println(len(p),p[0])}
`+main)
	checkProfiles(t, dir, "3 98\n3 98\n")
}
