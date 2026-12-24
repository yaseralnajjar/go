// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestCursorBounds(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"while", "i:=0;for i<len(p){_,width:=decode(p[i:]);i+=width};return len(p[:i])"},
		{"post", "i:=0;for w:=0;i<len(p);i+=w{_,w=decode(p[i:])};return len(p[:i])"},
		{"copies", "i:=0;for i<len(p){_,w:=decode(p[i:]);v:=w;i=i+v};return len(p[:i])"},
		{"ordered", "i:=0;_,w:=decode(p[i:]);i+=w;k:=i;for k<len(p){_,w:=decode(p[k:]);k+=w};return i+len(p[i:k])"},
		{"join", "i:=0;for i<len(p){var w int;if i==0{_,w=decode(p[i:])}else{w=size(p[i:])};i+=w};return len(p[:i])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "unicode/utf8"
func decode(p []byte)(rune,int){return utf8.DecodeRune(p)}
func size(p []byte)int{return len(p)}
func read(p []byte)int{`+tc.body+`}
func main(){p:=make([]byte,9);copy(p,"aπ水\xffxy");for i:=range 10{if read(p[:i])!=i{return}};println("ok")}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRejectCursorBounds(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"short guard", "n:=len(p);if n>=2{return int(p[n-3])};return 0"},
		{"short decrement", "n:=len(p);if n>=2{n-=3;return len(p[:n])};return 0"},
		{"replaced counter", "n:=len(p);if n>=2{n=1;return int(p[n-2])};return 0"},
		{"other buffer", "n:=len(q);if n>=2{return int(p[n-2])};return 0"},
		{"wrong input", "i:=0;_,w:=decode(q[i:]);i+=w;return len(p[:i])"},
		{"stale literal", "i:=0;for i<len(p){_,w:=decode(p[0:]);i+=w};return len(p[:i])"},
		{"whole input", "i:=0;for i<len(p){_,w:=decode(p);i+=w};return len(p[:i])"},
		{"two steps", "i:=0;_,w:=decode(p[i:]);i+=w;i+=w;return len(p[:i])"},
		{"stale width", "i:=0;_,w:=decode(p[i:]);for i<len(p){i+=w};return len(p[:i])"},
		{"continue", "i:=0;for w:=0;i<len(p);i+=w{if i>0{continue};_,w=decode(p[i:])};return len(p[:i])"},
		{"width replaced", "i:=0;_,w:=decode(p[i:]);w=len(q);i+=w;return len(p[:i])"},
		{"upper only", "i:=0;w:=last(p[i:]);i+=w;return len(p[:i])"},
		{"cursor changed", "i:=0;_,w:=decode(p[i:]);i=len(q);i+=w;return len(p[:i])"},
		{"side write", "i:=0;_,w:=decode(p[i:]);if len(q)>0{i++};i+=w;return len(p[:i])"},
		{"lower replaced", "i:=0;j:=i;_,w:=decode(p[j:]);j+=w;i=len(q);return len(p[i:j])"},
		{"reverse", "i:=0;j:=i;_,w:=decode(p[j:]);j+=w;return len(p[j:i])"},
		{"reset", "i:=0;_,w:=decode(p[i:]);i+=w;j:=i;if len(q)>0{j=0};return len(p[i:j])"},
		{"tuple", "i:=0;i,w:=pair(p[i:]);i+=w;return len(p[:i])"},
		{"changed high", "j:=len(p);j,w:=pair(p[:j]);return int(p[j-w])"},
		{"changed low", "i:=0;i,w:=pair(p[i:len(p)]);i+=w;return int(p[i-1])"},
		{"empty width", "i:=0;_,w:=decode(p[i:i]);i+=w;return int(p[i-1])"},
		{"wrong result", "x,_:=pair(p);return int(p[x-1])"},
		{"changed width", "var w int;w,w=reverse(p);return int(p[w-1])"},
		{"trim too much", "if len(p)>0{drop:=1;if len(p)>1{drop=3};return len(p[:len(p)-drop])};return 0"},
		{"stale floor", "if len(p)>1{p=p[:1];return int(p[len(p)-2])};return 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "unicode/utf8"
func decode(p []byte)(rune,int){return utf8.DecodeRune(p)}
func pair(p []byte)(int,int){return 4,len(p)}
func reverse(p []byte)(int,int){return len(p),4}
func last(p []byte)int{return len(p)-1}
func read(p,q []byte)int{`+tc.body+`}
func main(){p:=make([]byte,2);q:=make([]byte,8);println(read(p,q))}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestScanWords(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bufio"
func check(s string,eof bool,advance int,want string)bool{
 p:=make([]byte,len(s));copy(p,s)
 n,v,e:=bufio.ScanWords(p,eof)
 if e!=nil||n!=advance||string(v)!=want{return false}
 if len(v)==0{return v==nil}
 v[0]='*'
 for _,b:=range p{if b=='*'{return true}}
 return false
}
func main(){
 if check("",true,0,"")&&check(" \t\r",false,3,"")&&
 check(" abc",false,1,"")&&check(" abc",true,4,"abc")&&
 check("\u3000π\u00a0def",false,7,"π")&&check("\xff z",false,2,"\xff")&&
 check("\xe2\x82",true,2,"\xe2\x82")&&check("\n🌊",true,5,"🌊"){println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestCursorInputWindow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "unicode/utf8"
func last(p []byte, i, j int) int {
	if i < 0 || i >= j || j > len(p) {return 0}
	_, w := utf8.DecodeRune(p[i:j])
	i += w
	return int(p[i-1])
}
func main() {
	p := []byte("aπ水")
	println(last(p, 1, 3), last(p, 3, 5))
}`)
	checkProfiles(t, dir, "128 230\n")
}
