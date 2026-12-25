// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const stringFactories = `package leaf
func Same(s string)string{return s}
func Relay[T ~string](s T) T {return s}
func Copy(b []byte) string{return string(b)}
func Join(a,b string)string{return a+b}
func Forward(a,b string)string{return Join(a,b)}
func Maybe(n int,s string)string{
	if n==0{return s}
	if n==1{return "constant"}
	if n==2{return ""}
	return s+"!"
}
func Choose(b bool,s string)string{
	if b{return s+"!"}
	a:=s+s
	return a
}
`

func TestReturnedString(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", stringFactories)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func top(a,b string)string{
	v:=leaf.Forward(a,b)
	return v
}
func verify(s string)bool{return s=="ab/abab!"}
func main(){
	b:=make([]byte,2)
	b[0]='a'
	b[1]='b'
	copy:=leaf.Copy(b)
	b[0]='x'
	x:=leaf.Choose(false,copy)
	y:=leaf.Choose(true,x)
	key:=top(copy,"/")
	row:=leaf.Join(key,y)
	v:=row
	empty:=top("","")
	if verify(v) && len(empty)==0 && len(v)>3 && v[3:]=="abab!" && b[0]=='x'{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestReturnedStringDiscard(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", stringFactories)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
var calls int
func makeText(s string)string{calls++;return leaf.Join(s,s)}
func main(){
    makeText("a")
    _=makeText("b")
    if calls==2{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestReturnedStringReject(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", stringFactories)
	const header = `package main
import "example.org/check/leaf"
func makeText(s string)string{return leaf.Join(s,s)}
func retain(s string)string{return s}
`
	for _, src := range []string{
		"func main(){go makeText(\"a\")}",
		"func main(){f:=makeText;fp:=&f;_=(*fp)(\"a\")}",
		"func main(){defer makeText(\"a\")}",
		"func main(){s:=makeText(\"a\");var out string;out=retain(s);println(out)}",
		"func main(){s:=makeText(\"a\");f:=func(){println(s)};f()}",
		`func main(){var s string;{x:=makeText("a");s=leaf.Same(x)};println(s)}`,
		`func main(){x:=makeText("a");y:=leaf.Same(x);y="b";println(y)}`,
		`func main(){x:=makeText("a");y:=leaf.Same(x);f:=func(){println(y)};f()}`,
		`func bad(s string)string{x:=makeText(s);y:=x[:1];z:=leaf.Same(y);return z};func main(){s:=bad("a");println(s)}`,
		`func bad(s string)string{x:=makeText(s);y:=leaf.Same(x);return y[1:]};func main(){s:=bad("a");println(s)}`,
		"func bad(s string)string{x:=makeText(s);return x[:1]};func main(){s:=bad(\"a\");println(s)}",
		"func bad(s string)string{x:=makeText(s);y:=x[:1];return y};func main(){s:=bad(\"a\");println(s)}",
		"func bad(s string)(r string){r=s+s;return};func main(){s:=bad(\"a\");println(s)}",
	} {
		write(t, dir, "main.go", header+src)
		if out, err := build(t, dir); err != nil {
			t.Fatalf("ordinary %s: %v %s", src, err, out)
		}
		if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
			t.Fatalf("expected rejection of %s: %v %s", src, err, out)
		}
	}
}

func TestReturnedStringPrint(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func run(x string,n int)string{
	s:=x+x
	if n==0{return s}
	if n==1{a:=s;b:=a;return b}
	if n==2{t:=s;return t}
	return s+x
}
func main(){
	println(run("a",0))
	println(run("b",1))
	println(run("c",2))
	println(run("d",3))
	s:=make([]byte,3)
	println(string(s))
}`)
	checkProfiles(t, dir, "aa\nbb\ncc\nddd\n\x00\x00\x00\n")
}

func TestReturnedStringOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func text(x string)string{print(x);return x+x}
func step()int{print("!");return 2}
func main(){
 println(text("a"),text("b")==text("c"),step()+len(text("d")))
}`)
	checkProfiles(t, dir, "abc!daa false 4\n")
}

func TestReturnedStringMixed(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", stringFactories)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func both(s string)string{
	x:=s+s
	if s=="a"{return s}
	return x
}
func choose(s string)string{
	if s==""{return "x"}
	return leaf.Join(s,s)
}
func main(){
	src:=both("a")
	a:=leaf.Maybe(0,src)
	b:=leaf.Maybe(1,src)
	c:=leaf.Maybe(2,src)
	d:=leaf.Maybe(3,src)
	e:=choose("")
	f:=choose(a)
	g:=both("b")
	if a=="a"&&b=="constant"&&c==""&&d=="a!"&&e=="x"&&f=="aa"&&g=="bb"{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestReturnedStringRelay(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", stringFactories)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func identity(s string)string{return s}
func relay(s string)string{
	x:=s+s
	y:=leaf.Same(x)
	z:=identity(y)
	return z
}
func main(){
	r:=relay("ab")
	x:=leaf.Same(r)
	if len(x)==4 {
		part:=x[1:3]
		y:=identity(part)
		if leaf.Same(y)=="ba" {println(identity(r))}
	}
}`)
	checkProfiles(t, dir, "abab\n")
}

func TestGenericStringRelay(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", stringFactories)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type label string
func identity[T any](v T) T {return v}
func makeText(s string) string {
	x:=s+s
	y:=leaf.Relay(x)
	z:=identity(y)
	return z
}
func main(){
	x:=makeText("ab")
	y:=label(x)
	z:=leaf.Relay(y)
	if len(z)!=4 || z[3]!='b' {return}
	for range 4 {
		part:=z[1:3]
		v:=identity(part)
		if leaf.Relay(v)!="ba" {return}
	}
	if identity(42)==42 {println(z)}
}`)
	checkProfiles(t, dir, "abab\n")
}

func TestGenericStringRelayReject(t *testing.T) {
	for _, tc := range []struct{ name, helper, body string }{
		{"escape", "", `var out string;{s:=leaf.Join("a","b");out=leaf.Relay(s)};println(out)`},
		{"reassign", "", `s:=leaf.Join("a","b");v:=leaf.Relay(s);v="c";println(v)`},
		{"capture", "", `s:=leaf.Join("a","b");v:=leaf.Relay(s);f:=func(){println(v)};f()`},
		{"different result", `func shorter[T ~string](s T) T {return s[:0]}`, `s:=leaf.Join("a","b");x:=shorter(s);println(x[1])`},
		{"other input", `func second[T ~string](a,b T) T {return b}`, `s:=leaf.Join("a","b");x:=second(s,"");println(x[1])`},
		{"partial return", `func partial() string {s:=leaf.Join("a","b");v:=s[1:];w:=leaf.Relay(v);return w}`, `println(partial())`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", stringFactories)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
`+tc.helper+`
func main(){`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}
