// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"path/filepath"
	"testing"
)

const readBytesBody = `
func Sum(p []byte)int{
	if p==nil{return -1}
	n:=0
	for _,b:=range p{n+=int(b)}
	return n
}
func Scaled(mult int,p []byte,delta int)int{return mult*Sum(p)+delta}
func Relay(p []byte)int{return Sum(p)}
`

func TestLendBytes(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"controls", "return leaf.Scaled(2,[]byte(s),3)", "591"},
		{"owned controls", "x:=s+s;return leaf.Scaled(2,[]byte(x),3)", "1179"},
		{"local", "return Relay([]byte(s))", "294"},
		{"import", "return leaf.Relay([]byte(s))", "294"},
		{"literal", `return leaf.Sum([]byte("abc"))`, "294"},
		{"empty", `return leaf.Sum([]byte(""))`, "0"},
		{"zero", "var x string;return leaf.Sum([]byte(x))", "0"},
		{"invalid", `return leaf.Sum([]byte("\xff\x00\x01"))`, "256"},
		{"snapshot", `x:=s+s;return leaf.Sum([]byte(x))`, "588"},
		{"view", `if len(s)<2{return -1};x:=s[1:];return leaf.Sum([]byte(x))`, "197"},
		{"repeated", `x:=s+s;n:=leaf.Sum([]byte(x));return n+leaf.Sum([]byte(x))`, "1176"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", "package leaf\n"+readBytesBody)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
`+readBytesBody+`
func read(s string)int{`+tc.body+`}
func main(){if leaf.Sum(nil)==-1{println(read("abc"))}}`)
			checkProfiles(t, dir, tc.want+"\n")
		})
	}
}

func TestLendBytesReject(t *testing.T) {
	for _, tc := range []struct{ name, helper, body string }{
		{"mutable second", "func Use(n int,p []byte)int{if len(p)>0{p[0]++};return n}", "var fd [2]int;return leaf.Use(fd[0],[]byte(s))"},
		{"capacity second", "func Use(n int,p []byte)int{return n+cap(p)}", "return leaf.Use(1,[]byte(s))"},
		{"control call", "func Use(p []byte,n int)int{return n+len(p)}", "return leaf.Use([]byte(s),len(source(s)))"},
		{"mutate", "func Use(p []byte)int{if len(p)>0{p[0]++};return len(p)}", "return leaf.Use([]byte(s))"},
		{"forward write", "func put(p []byte){if len(p)>0{p[0]=0}};func Use(p []byte)int{put(p);return len(p)}", "return leaf.Use([]byte(s))"},
		{"capacity", "func Use(p []byte)int{return cap(p)}", "return leaf.Use([]byte(s))"},
		{"forward capacity", "func space(p []byte)int{return cap(p)};func Use(p []byte)int{return space(p)}", "return leaf.Use([]byte(s))"},
		{"retained", "func Use(p []byte)[]byte{return p}", "x:=leaf.Use([]byte(s));return len(x)"},
		{"deferred", "func Use(p []byte)int{return len(p)}", "defer leaf.Use([]byte(s));return 0"},
		{"sibling capacity", "func Use(a,b []byte)int{return len(a)+cap(b)}", "return leaf.Use([]byte(s),[]byte(s))"},
		{"sibling call", "func Use(a,b []byte)int{return len(a)+len(b)}", "return leaf.Use([]byte(s),[]byte(source(s)))"},
		{"call operand", "func Use(p []byte)int{return len(p)}", "return leaf.Use([]byte(source(s)))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", "package leaf\n"+tc.helper)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func source(s string)string{return s}
func read(s string)int{`+tc.body+`}
func main(){println(read("abc"))}`)
			rejectProfiles(t, dir)
		})
	}
}

// A stale caller must not lend immutable storage to a replacement
// callee, even when the public Go signature is unchanged.
func TestStaleLendBytes(t *testing.T) {
	const prefix = "//go:noinline\nfunc Read(p []byte)int{"
	for _, tc := range []struct{ name, after string }{
		{"write", "if len(p)>0{p[0]=0};return len(p)}"},
		{"capacity", "return cap(p)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkStaleEffect(t, prefix+"return len(p)}", prefix+tc.after,
				`s:="abc";if leaf.Read([]byte(s))==3`, "byte slice parameter may mutate")
		})
	}
}

// The ownership proof must hold even if escape analysis leaves the
// ordinary conversion untouched. In particular, a nil string data pointer
// still gives a non-nil empty slice.
func TestLendBytesWithoutEscapeOptimization(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", "package leaf\n"+readBytesBody)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func read(s string)int{return leaf.Sum([]byte(s))}
func main(){var s string;if read(s)==0 && read("abc")==294{println("ok")}}`)
	for _, flags := range []string{"-d=zerocopy=0", "-N -l -d=zerocopy=0"} {
		if out, err := build(t, dir, "-ownership", "-gcflags=example.org/check="+flags); err != nil {
			t.Fatalf("%s: %v %s", flags, err, out)
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "ok\n" {
			t.Fatalf("%s: %v %q", flags, err, out)
		}
	}
}

// The two conversions must have distinct backing arrays. Writing through
// either one cannot change the other or the string that supplied both.
func TestByteArguments(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Use(a,b []byte)int{return len(a)+len(b)}
func Edit(a,b []byte)int{
 if len(a)==0||len(b)==0{return 0}
 a[0]='x'
 b[0]++
 return int(a[0])*1000+int(b[0])
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func read(s string) int{return leaf.Use([]byte(s),[]byte(s))}
func edit(s string) int{
 n:=leaf.Edit([]byte(s),[]byte(s))
 println(s)
 return n
}
func main(){println(read("abc"));println(edit("abc"));println(edit(""))}`)
	checkProfiles(t, dir, "6\nabc\n120098\n\n0\n")
}

func TestRangeStringBytes(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func read(s string) int {
	n:=0
	for i,c:=range []byte(s){
		n+=i+int(c)
		s=""
	}
	return n
}
func main(){
	println(read("A\x00\xff"),read(""),read("あ"))
	b:=[]byte("abc")
	s:=string(b)
	n:=0
	for _,c:=range []byte(s){n+=int(c);b[0]++}
	println(n,s,b[0])
	n=0
	for i,c:=range []byte("a\xffb"){if i==1{continue};n+=int(c)}
	println(n)
}`)
	checkProfiles(t, dir, "323 0 489\n294 abc 100\n195\n")
}

// Eager argument evaluation can give a mutable reader a private copy.
// Check both the mutation and isolation from the source string.
func TestByteControlCopy(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Use(n int, p []byte)int{
 if len(p)==0{return n}
 p[0]++
 return int(p[0])+n
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func edit(s string)int{return leaf.Use(1,[]byte(s))}
func main(){s:="abc";println(edit(s),s)}`)
	checkProfiles(t, dir, "99 abc\n")
}
