// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"path/filepath"
	"testing"
)

func TestCallbackString(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"map", `n:=0
		s:=strings.Map(func(r rune)rune{
			n++
			switch r {
			case 'x':return -1
			case 'A':return '😀'
			case 'B':return 0xd800
			case 'C':return 0x110000
			}
			return r
		},"xA\xffπB\x00C")
		if n!=7||s!="😀�π�\x00�"{return}`},
		{"valid", `s:=strings.ToValidUTF8("\xff\xfeπ\xe2\x82�\xed\xa0\x80Z\xd0","X\xff")
		if s!="X\xffπX\xff�X\xffZX\xff"{return}`},
		{"trim", `a:="\xffπ";s:=a+"x"+a
		want:='x'
		v:=strings.TrimFunc(s,func(r rune)bool{return r!=want})
		left:=strings.TrimLeftFunc(s,skip)
		right:=strings.TrimRightFunc(s,skip)
		if v!="x"||left!="x\xffπ"||right!="\xffπx"{return}`},
		{"state", `n:=0
		a:="π";s:=a+"xπ";v:=strings.TrimFunc(s,func(r rune)bool{n++;return n!=2})
		if v!=""||n!=4{return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "strings"
func skip(r rune)bool{return r!='x'}
func main(){`+tc.body+`;println("pass")}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestCallbackStringImport(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Choose(s string, f func(int) bool) string {
	if f(len(s)) { return s }
	return s+s
}
func Tail(s string, f func(int) bool) string {
	if len(s)>0 && f(len(s)){ return s[1:] }
	return s
}`)
	write(t, dir, "relay/relay.go", `package relay
import "example.org/check/leaf"
func Select(s string, f func(int)bool) string {return leaf.Choose(s,f)}
func View(s string, f func(int)bool) string {return leaf.Tail(s,f)}`)
	write(t, dir, "main.go", `package main
import "example.org/check/relay"
func odd(i int)bool{return i&1!=0}
func choose(x string)string{
	s:=x+x
	n:=len(x)
	return relay.Select(s,func(i int)bool{return i==n+2})
}
func main(){
	for range 1000{
		a:=choose("xy")
		b:=choose("z")
		c:=relay.View(a,odd)
		d:=relay.View(b,func(i int)bool{return i==4})
		if a!="xyxy"||b!="zzzz"||c!="xyxy"||d!="zzz"{return}
	}
	println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestCallbackStringReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"escape", `func main(){var v string;{x:="xy";s:=x+x;v=leaf.Trim(s,yes)};println(v)}`},
		{"return", `func f(x string)string{s:=x+x;return leaf.Trim(s,yes)};func main(){println(f("a"))}`},
		{"second", `func main(){x:="x";s:=x+x;v:=leaf.Other("",s,yes);println(v)}`},
		{"borrowed local", `func main(){v:=leaf.Local("a",yes);println(v)}`},
		{"index", `func main(){x:="x";s:=x+x;v:=leaf.Trim(s,yes);println(v[1])}`},
		{"nil", `func main(){println(leaf.Trim("x",nil))}`},
		{"defer", `func main(){defer leaf.Trim("x",yes)}`},
		{"go", `func main(){go leaf.Trim("x",yes)}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
func Trim(s string,f func()bool)string{if f(){return s[:0]};return s}
func Other(s,t string,f func()bool)string{if f(){return t};return s[:0]}
func Local(s string,f func()bool)string{x:=s+s;if f(){return x[:0]};return s}`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func yes()bool{return true}
`+tc.body)
			rejectProfiles(t, dir)
		})
	}
}

// Compare all byte pairs, including truncated sequences. Mix the sequence
// of calls into the digest as well as the returned bytes. A trim that
// probes a discarded prefix or maps a byte twice must disagree with Go.
func TestCallbackStringBytes(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strings"

func hash(h uint64,s string)uint64{
	h=h*257+uint64(len(s))
	for i:=range len(s){h=h*257+uint64(s[i])}
	return h
}
func skip(r rune)bool{return r==0xfffd||r<32}
func sample(h uint64,i int)uint64{
	b:=make([]byte,2)
	b[0]=byte(i>>8)
	b[1]=byte(i)
	s:=string(b)
	trace:=uint64(1)
	t:=strings.TrimFunc(s,func(r rune)bool{
		trace=trace*65537+uint64(r)
		return trace&3!=0
	})
	l:=strings.TrimLeftFunc(s,skip)
	u:=strings.TrimRightFunc(s,skip)
	v:=strings.ToValidUTF8(s,"X\xff")
	e:=strings.ToValidUTF8(s,"")
	m:=strings.Map(func(r rune)rune{
		trace=trace*65537+uint64(r)
		if r&3==0{return -1}
		if r&3==1{return 0x1f4a1}
		if r&3==2{return 0x110000}
		return r
	},s)
	return hash(hash(hash(hash(hash(hash(h^trace,t),l),u),v),e),m)
}
func main(){
	h:=uint64(0)
	for i:=range 1<<16{h=sample(h,i)}
	println(h)
}`)
	if out, err := build(t, dir); err != nil {
		t.Fatalf("ordinary: %v %s", err, out)
	}
	want, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
	if err != nil || len(want) == 0 {
		t.Fatalf("ordinary: %v %q", err, want)
	}
	checkProfiles(t, dir, string(want))
}

// The template signature is identical, but the second body can retain
// the caller's second argument. An old specialization must not link.
func TestStaleCallbackString(t *testing.T) {
	const prefix = "//go:noinline\nfunc Read(s,t string,f func()bool)string{"
	checkStaleEffect(t, prefix+`if f(){return s+s};return s}`, prefix+`if f(){return t};return s[:0]}`,
		`x:="x";s:=x+x;v:=leaf.Read("a",s,func()bool{return true});if v=="aa"`, "owned string cannot")
}
