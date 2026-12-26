// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestLengthResult(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"length", "func Find(b []byte)int{return len(b)}", "n:=leaf.Find(p);if n>=0{v:=p[:n];if len(v)==5{println(\"ok\")}}"},
		{"failure", "func Find(b []byte)int{if len(b)==5{return -1};return len(b)}", "n:=leaf.Find(p);if n>=0{v:=p[n:];println(len(v))}else{println(\"ok\")}"},
		{"strict offset", "func Find(b []byte)int{n:=len(b);for len(b)>0{if b[0]=='c'{return n-len(b)};b=b[1:]};return -1}", "i:=leaf.Find(p);if i>=0 && p[i]=='c' && len(p[i+1:])==2{println(\"ok\")}"},
		{"consumed suffix", "func Find(b []byte)int{n:=len(b);if len(b)>0{b=b[1:]};return n-len(b)}", "n:=leaf.Find(p);if len(p[n:])==4{println(\"ok\")}"},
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
		{"exhausted", "n:=len(p);for len(p)>0{p=p[1:]};return n-len(p)", "n:=leaf.Find(p,q);if n>=0{println(p[n])}"},
		{"stale minimum", "n:=len(p);if len(p)>0{p=p[1:];return n-len(p)};return -1", "n:=leaf.Find(p,q);if n>=0{println(len(p[n+1:]))}"},
		{"unrelated suffix", "n:=len(p);if len(p)>0{p=p[1:]};return n-len(q)", "n:=leaf.Find(p,q);println(len(p[n:]))"},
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

func TestLengthResultFlow(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"guard before copy", "n:=size(p);if n<0{return 0};k:=n;n=-1;return len(p[:k])"},
		{"guard after copy", "n:=size(p);k:=n;n=-1;if k<0{return 0};return len(p[:k])"},
		{"join", "n:=size(p);if n<0{return 0};if odd{m:=other(p);if m<0{return 0};n=m};return len(p[:n])"},
		{"backedge", "n:=size(p);if n<0{return 0};for range 2{if odd{n=other(p);if n<0{return 0}}};return len(p[:n])"},
		{"tuple", "n:=size(p);if odd{n,_=read(p)};if n<0{return 0};return len(p)-len(p[n:])"},
		{"index", "n:=size(p);k:=n;if k>=3{return int(p[2])};if n<0{return 0};return len(p[:n])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func size(p []byte)int{if len(p)==0{return -1};return len(p)}
func other(p []byte)int{return len(p)}
func read(p []byte)(int,error){return len(p),nil}
func length(p []byte,odd bool)int{`+tc.body+`}
func main(){p:=make([]byte,3);p[2]=3;for i:=range 4{if length(p[:i],true)!=i||length(p[:i],false)!=i{return}};println("ok")}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRejectLengthResultFlow(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"unguarded join", "n:=size(p);if n<0{return 0};if odd{n=size(p)};return len(p[:n])"},
		{"backedge", "n:=size(p);if n<0{return 0};for range 2{if odd{n=size(p)}};return len(p[:n])"},
		{"sibling", "n:=size(p);k:=size(q);if k<0{return 0};return len(p[:n])"},
		{"mixed header", "n:=size(p);if odd{n=size(q)};if n<0{return 0};return len(p[:n])"},
		{"nonzero", "n:=size(p);if n!=0{return int(p[0])};return 0"},
		{"inverted", "n:=size(p);if n<0{return len(p[:n])};return 0"},
		{"overwrite", "n:=size(p);if n<0{return 0};n++;return len(p[:n])"},
		{"generation", "n:=size(q);for i:=range 2{b:=make([]byte,2-i);if i==0{n=size(b);continue};if n>=2{return int(b[1])}};return 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func size(p []byte)int{if len(p)==0{return -1};return len(p)}
func length(p,q []byte,odd bool)int{`+tc.body+`}
func main(){p:=make([]byte,0);q:=make([]byte,3);println(length(p,q,true))}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestLoopSearchBounds(t *testing.T) {
	for _, tc := range []struct{ name, decl string }{
		{"first", "for i,b:=range p{if b=='x'{return i}};return -1"},
		{"last", "match:=-1;for i,b:=range p{if b=='x'{match=i}};return match"},
		{"copy", "n:=-1;for i:=range len(p){j:=i;if p[i]=='x'{n=j}};return n"},
		{"join", "n:=-1;for i,b:=range p{if b=='x'{n=i;break}};if n<0{return -1};v:=n;return v"},
		{"forward", "idx:=bytes.IndexAny(p,\"x\");return idx"},
		{"last rune", "idx:=bytes.LastIndexAny(p,\"x\");return idx"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			imports := ""
			if strings.Contains(tc.decl, "bytes.") {
				imports = "import \"bytes\"\n"
			}
			write(t, dir, "leaf/leaf.go", "package leaf\n"+imports+"func Match(p []byte)int{"+tc.decl+"}")
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func scan(p []byte)int{
	n:=leaf.Match(p)
	if n<0{return -1}
	return len(p[:n])
}
func main(){p:=[]byte("πxn");q:=[]byte("abc");if scan(p)==2&&scan(q)==-1&&scan(q[:0])==-1{println("ok")}}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRejectLoopSearchBounds(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"other range", "for i:=range q{return i};return -1"},
		{"value", "for _,v:=range p{return int(v)};return -1"},
		{"zero trips", "n:=1;for i:=range p{n=i};return n"},
		{"overwrite", "for i:=range p{i=9;return i};return -1"},
		{"other arm", "n:=-1;for i,b:=range p{if b>0{n=i}else{n=len(q)}};return n"},
		{"post", "n:=-1;for i:=range p{n=i};n++;n++;return n"},
		{"rebound", "p=q;for i:=range p{return i};return -1"},
		{"oversized range", "for i:=range len(p)+2{return i};return -1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func match(p,q []byte)int{`+tc.body+`}
func scan(p,q []byte)int{n:=match(p,q);if n<0{return -1};return len(p[:n])}
func main(){p:=make([]byte,1);q:=make([]byte,8);println(scan(p,q))}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestSearchCapacityReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"capacity", "return cap(p[:n])"},
		{"indirect", "return space(p[:n])"},
		{"copy", "q:=p[:n];return cap(q)"},
		{"spare", "return len(p[:cap(p)])"},
		{"second slice", "q:=p[:n];return len(q[:cap(q)])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
func match(p []byte)int{for i:=range p{return i};return -1}
func space(p []byte)int{return cap(p)}
func Read(p []byte)int{n:=match(p);if n<0{return 0};`+tc.body+`}`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func read(s string)int{p:=[]byte(s);return leaf.Read(p)}
func main(){println(read("abc"))}`)
			rejectProfiles(t, dir)
		})
	}
}
