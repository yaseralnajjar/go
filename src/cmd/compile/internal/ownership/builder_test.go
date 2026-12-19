// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestBuilder(t *testing.T) {
	testBuilder(t, "strings", "strings.Builder")
}

func TestBytesBuffer(t *testing.T) {
	testBuilder(t, "bytes", "bytes.Buffer")
}

func testBuilder(t *testing.T, pkg, typ string) {
	for _, tc := range []struct{ name, body string }{
		{"reset", `b.WriteString("abcd");s:=b.String();b.Reset();b.WriteByte(1);t:=b.String();if b.Len()==1&&s=="abcd"&&t=="\x01"{println("ok")}`},
		{"repeated reset", `for i:=range 2048{b.Reset();b.WriteByte(byte(i));b.WriteString("ab")};s:=b.String();if s=="\xffab"{println("ok")}`},
		{"conditional", `if n,e:=b.WriteString("abc"); n==3&&e==nil&&b.Len()==3{println("ok")}`},
		{"prefix", `p:=[]byte{1,2,3};n,e:=b.Write(p[1:]);if n==2&&e==nil&&b.Len()==2{println("ok")}`},
		{"rune", `n,e:=b.WriteRune('🌍');b.WriteRune(-1);b.WriteRune('π');s:=b.String();if n==4&&e==nil&&s=="🌍�π"{println("ok")}`},
		{"rune loop", `for i:=range 128{b.WriteRune(rune(i))};if b.Len()==128{println("ok")}`},
		{"discard", `b.Len();b.String();println("ok")`},
		{"count", `n,e:=b.WriteString("hello");if e==nil&&n==5&&b.Len()==5{println("ok")}`},
		{"bytes", `p:=[]byte{1,2,3};n,e:=b.Write(p);if e==nil&&n==3&&b.Len()==3{println("ok")}`},
		{"blank count", `_,e:=b.WriteString("hello");if e==nil&&b.Len()==5{println("ok")}`},
		{"blank error", `n,_:=b.WriteString("abc");if n==3&&b.Len()==3{println("ok")}`},
		{"byte error", `e:=b.WriteByte('a');if e==nil&&b.Len()==1{println("ok")}`},
		{"if byte", `if err:=b.WriteByte(5);err==nil{if b.Len()==1{println("ok")}}`},
		{"shadow", `b.WriteByte('x');{var b accumulator;b.WriteString("yy");if b.Len()!=2{return}};if b.Len()==1{println("ok")}`},
		{"branch", `for i:=range 100{if i&1==1{b.Reset()};b.WriteByte('a')};if b.Len()==1{println("ok")}`},
		{"empty", `s:=b.String();if len(s)==0&&b.Len()==0{println("ok")}`},
		{"snapshot", `b.WriteString("hello");old:=b.String();b.WriteByte('!');p:=[]byte{1,2};b.Write(p);p[0]=99;now:=b.String();if b.Len()==8&&old=="hello"&&now=="hello!\x01\x02"{println("ok")}`},
		{"independent", `var a accumulator;b.WriteString("ab");s:=b.String();a.WriteString(s);a.WriteString(s);b.WriteString(s);one:=a.String();two:=b.String();if one==two&&one=="abab"{println("ok")}`},
		{"loop", `for i:=range 10000{b.WriteByte(byte(i))};v:=b.String();if len(v)==10000&&v[9999]==15{println("ok")}`},
		{"nested length", `b.WriteString("abcd");b.WriteByte(byte(b.Len()));s:=b.String();if s=="abcd\x04"{println("ok")}`},
		{"repeated writes", `for range 4096{b.WriteString("abc")};if b.Len()==12288{println("ok")}`},
		{"empty writes", `p:=[]byte{};n,e:=b.Write(p);m,f:=b.WriteString("");if n==0&&m==0&&e==nil&&f==nil&&b.Len()==0{println("ok")}`},
		{"reassign", `n,e:=b.WriteString("ab");if e!=nil||n!=2{return};n,e=b.WriteRune('π');if e==nil&&n==2&&b.Len()==4{println("ok")}`},
		{"declared", `var n int;var e error;n,e=b.WriteRune(-1);if e==nil&&n==3&&b.Len()==3{println("ok")}`},
		{"mixed error", `e:=b.WriteByte('a');if e!=nil{return};n,e:=b.WriteString("bc");if n==2&&e==nil&&b.Len()==3{println("ok")}`},
		{"mixed count", `n:=2;p:=[]byte{1,2,3};n,e:=b.Write(p[1:n]);if e==nil&&n==1&&b.Len()==1{println("ok")}`},
		{"byte reassign", `e:=b.WriteByte('a');if e!=nil{return};e=b.WriteByte('b');if e==nil&&b.Len()==2{println("ok")}`},
		{"discard writes", `_,_=b.WriteRune('π');_=b.WriteByte(1);if b.Len()==3{println("ok")}`},
		{"if reassign", `var e error;for range 8{if _,e=b.WriteString("abc");e!=nil{return}};if b.Len()==24{println("ok")}`},
		{"loop count", `n:=0;for range 8{if n,_=b.WriteString("abc");n!=3{return}};if n==3&&b.Len()==24{println("ok")}`},
		{"copy input", `p:=[]byte{1,2,3};b.Write(p);p[0]=9;v:=b.String();if v=="\x01\x02\x03"{println("ok")}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "`+pkg+`"
type accumulator = `+typ+`
func main(){var b accumulator;`+tc.body+"}")
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestBuilderReturn(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "strings"
func Row(s string,n int) string{
 var b strings.Builder
 for range n{b.WriteString(s);b.WriteByte(',')}
 return b.String()
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){s:=leaf.Row("Ω",4096);if len(s)==12288&&s[0]==206&&s[12287]==','{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestBuilderReject(t *testing.T) {
	testBuilderReject(t, "strings", "strings.Builder")
}

func TestBytesBufferReject(t *testing.T) {
	testBuilderReject(t, "bytes", "bytes.Buffer")
}

func testBuilderReject(t *testing.T, pkg, typ string) {
	for _, tc := range []struct{ name, body string }{
		{"copy", `other:=b;other.WriteByte(1)`},
		{"alias", `p:=&b;p.WriteByte(1)`},
		{"address", `p:=&b;if p==&b{println("same")}`},
		{"capture", `f:=func()int{return b.Len()};println(f())`},
		{"indexed count", `var a [8]int;a[b.Len()],_=b.WriteRune('a')`},
		{"field count", `var s struct{N int};s.N,_=b.WriteRune('a')`},
		{"indirect count", `n:=0;p:=&n;*p,_=b.WriteRune('a')`},
		{"boxed error", `var v any;v=b.WriteByte(1);println(v==nil)`},
		{"nil pointer", `var p *accumulator;println(p.String())`},
		{"defer", `defer b.WriteByte(1)`},
		{"worker", `go b.WriteString("more")`},
		{"method value", `f:=b.String;s:=f();println(s)`},
		{"interface", `var w interface{ WriteByte(byte)error }=&b;w.WriteByte(1)`},
		{"array", `var a [1]accumulator;a[0]=b;a[0].Reset()`},
		{"escape", `_ = any(&b)`},
		{"late copy", `other:=b;_ = other.Len()`},
		{"reset copy", `b.Reset();v:=b;v.WriteByte(1)`},
		{"go closure", `go func(){b.WriteByte(1)}()`},
		{"deferred closure", `defer func(){b.WriteByte(1)}()`},
		{"aliased method", `x:=&b;f:=x.Len;println(f())`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "`+pkg+`"
type accumulator = `+typ+`
func main(){var b accumulator;b.WriteString("hello");`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestBuilderLibraryEncoding(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "strings"
func Encode(r rune)string{
	var b strings.Builder
	b.WriteRune(r)
	return b.String()
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	a:=leaf.Encode(-1)
	b:=leaf.Encode(0xd800)
	c:=leaf.Encode(0x10ffff)
	d:=leaf.Encode(0x110000)
	if a=="�"&&b==a&&d==a&&c=="\U0010ffff"{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestBuilderArgumentEvaluation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strings"
func next(p *int)byte{*p++;return byte(*p)}
func main(){
	var b strings.Builder
	n:=0
	err:=b.WriteByte(next(&n))
	s:=b.String()
	if err==nil&&n==1&&s=="\x01"{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestBytesBufferSnapshot(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "bytes"
func Row(s string) string {
	var b bytes.Buffer
	b.WriteString(s)
	b.WriteRune(-1)
	v:=b.String()
	b.Reset()
	b.WriteByte(1)
	return v
}`)
	write(t, dir, "main.go", `package main
import ("bytes";"strings";"example.org/check/leaf")
func main(){
	var a strings.Builder
	var b bytes.Buffer
	s:=leaf.Row("row")
	a.WriteString(s)
	b.WriteString(s)
	a.WriteRune('π')
	b.WriteRune('π')
	x:=a.String()
	y:=b.String()
	if x==y&&x=="row�π"{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// A failing source expression must leave both the receiver and the
// destination count unmodified. The defer observes the old count.
func TestBuilderWriteRecovery(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bytes"
func run(i int) {
	var b bytes.Buffer
	n,err:=b.WriteString("abc")
	if err!=nil || n!=3 {return}
	defer func(){if recover()!=nil && n==3 {println("recovered")}}()
	p:=[]byte{65,66}
	n,err=b.Write(p[:i])
	if err==nil && n==1 && b.Len()==4 {println("ok")}
}
func main(){run(-1);run(1);run(3)}`)
	checkProfiles(t, dir, "recovered\nok\nrecovered\n")
}
