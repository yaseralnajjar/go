// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestLengthResult(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"length", "func Find(b []byte)int{return len(b)}", "n:=leaf.Find(p);if n>=0{v:=p[:n];if len(v)==5{println(\"ok\")}}"},
		{"failure", "func Find(b []byte)int{if len(b)==5{return -1};return len(b)}", "n:=leaf.Find(p);if n>=0{v:=p[n:];println(len(v))}else{println(\"ok\")}"},
		{"entry length", "func Find(b []byte)int{n:=len(b);for len(b)>0{if b[0]=='c'{return n-len(b)};b=b[1:]};return -1}", "if n:=leaf.Find(p);n>=0{v:=p[:n];if len(v)==2{println(\"ok\")}}"},
		{"forward conversion", "func find(s string)int{return len(s)-len(\"de\")};func Find(p []byte)int{return find(string(p))}", "n:=leaf.Find(p);if n<0{return};v:=p[n:];if len(v)==2&&v[0]=='d'{println(\"ok\")}"},
		{"second parameter", "func Find(x,p []byte)int{return len(p)-len(x)}", "q:=make([]byte,2);n:=leaf.Find(q,p);if n>=0{v:=p[:n];if len(v)==3{println(\"ok\")}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", "package leaf\n"+tc.decl)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){p:=make([]byte,5);copy(p,"abcde");`+tc.body+`}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRejectLengthResult(t *testing.T) {
	const size = "return len(p)"
	const use = "n:=leaf.Find(p,q);if n>=0{v:=p[:n];println(len(v))}"
	for _, tc := range []struct{ name, decl, body string }{
		{"negative", "if len(p)==2{return -1};return len(p)", "n:=leaf.Find(p,q);v:=p[:n];println(len(v))"},
		{"different input", "return len(q)", use},
		{"different paths", "if len(p)==2{return len(q)};return len(p)", use},
		{"replacement", "p=q;return len(p)", use},
		{"snapshot after replacement", "p=q;n:=len(p);return n-len(p)", use},
		{"unstable snapshot", "n:=len(p);n=len(q);return n-len(p)", use},
		{"too large", "return len(p)+1", use},
		{"capacity", "return cap(p)", use},
		{"negative offset", "return len(p)-(-1)", use},
		{"guard on other", "if len(p)==2{return -1};return len(p)", "n:=leaf.Find(p,q);if len(q)>=0{v:=p[:n];println(len(v))}"},
		{"header changed", size, "n:=leaf.Find(p,q);p=p[:1];if n>=0{v:=p[:n];println(len(v))}"},
		{"value changed", size, "n:=leaf.Find(p,q);n++;if n>=0{v:=p[:n];println(len(v))}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", "package leaf\nfunc Find(p,q []byte)int{"+tc.decl+"}")
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){p:=make([]byte,2);q:=make([]byte,7);`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestStaleLengthResult(t *testing.T) {
	const decl = "//go:noinline\nfunc Find(p []byte)int{return "
	checkStaleEffect(t, decl+"len(p)}", decl+"len(p)+1}",
		"p:=make([]byte,2);n:=leaf.Find(p);if n>=0&&len(p[:n])==2", "runtime.panicBounds")
}

func TestScanLines(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bufio"
func check(s string,eof bool,advance,size int)bool{
	p:=make([]byte,len(s))
	copy(p,s)
	n,v,err:=bufio.ScanLines(p,eof)
	if n!=advance||len(v)!=size||err!=nil{return false}
	if len(v)>0{if len(p)==0{return false};v[0]='*';return p[0]=='*'}
	return true
}
func main(){
	if check("",true,0,0)&&check("",false,0,0)&&check("\n",false,1,0)&&
		check("\r\n",false,2,0)&&check("hello\r\nrest",false,7,5)&&
		check("trailing\r",true,9,8)&&check("incomplete",false,0,0)&&
		check("abc\xffdefgh\nrest",true,10,9)&&check("last",true,4,4){println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}
