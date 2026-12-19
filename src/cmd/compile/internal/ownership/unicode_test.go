// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestUnicodeCases(t *testing.T) {
	dir := setup(t)
	var hash uint64
	for r := rune(0); r <= unicode.MaxRune; r++ {
		for which := range unicode.MaxCase {
			hash = hash*1099511628211 ^ uint64(unicode.To(which, r))
		}
	}
	write(t, dir, "main.go", fmt.Sprintf(`package main
import "unicode"
func main(){
    var h uint64
    for i:=range 0x110000{
        r:=rune(i)
        upper:=unicode.ToUpper(r)
        lower:=unicode.ToLower(r)
        title:=unicode.ToTitle(r)
        if upper!=unicode.To(0,r)||lower!=unicode.To(1,r)||title!=unicode.To(2,r){return}
        h=h*1099511628211^uint64(upper)
        h=h*1099511628211^uint64(lower)
        h=h*1099511628211^uint64(title)
    }
    if h==%d && unicode.To(-1,'A')=='�' && unicode.To(3,'k')=='�' && unicode.ToUpper(-1)==-1 && unicode.ToLower(0x110000)==0x110000{println("ok")}
}`, hash))
	checkProfiles(t, dir, "ok\n")
}

// Include every possible pair of leading bytes, truncated multi-byte
// sequences, invalid continuations, surrogate encodings and extrema.
func TestUnicodeDecoders(t *testing.T) {
	dir := setup(t)
	var data strings.Builder
	for i := range 1 << 16 {
		data.WriteByte(byte(i >> 8))
		data.WriteByte(byte(i))
		data.WriteByte(0xff)
	}
	data.WriteString("A\x00©€😀\uFFFD\U0010FFFF\xe0\x80\x81\xed\xa0\x80\xf0\x80\x80\x80\xf4\x90\x80\x80\xf0\x9f\x98")
	text := data.String()
	var hash uint64
	for i := 0; i <= len(text); i++ {
		r, n := utf8.DecodeRuneInString(text[i:])
		hash = hash*1099511628211 ^ uint64(r)<<8 ^ uint64(n)
	}
	write(t, dir, "main.go", fmt.Sprintf(`package main
import "unicode/utf8"
func digest(s string) uint64{
    b:=make([]byte,%d)
    copy(b,s)
    var h uint64
    for i:=range len(s){
        if i>=len(b){return 0}
        r,n:=utf8.DecodeRuneInString(s[i:])
        rb,nb:=utf8.DecodeRune(b[i:])
        if r!=rb || n!=nb{return 0}
        h=h*1099511628211^uint64(r)<<8^uint64(n)
    }
    r,n:=utf8.DecodeRuneInString("")
    rb,nb:=utf8.DecodeRune(b[:0])
    if r!=rb||n!=nb{return 0}
    return h*1099511628211^uint64(r)<<8^uint64(n)
}
func main(){if digest(%q)==%d{println("ok")}}`, len(text), text, hash))
	checkProfiles(t, dir, "ok\n")
}

func TestUnicodeEqualFold(t *testing.T) {
	dir := setup(t)
	values := []string{"", "a", "aB", "AB", "abc", "ABC", "A\x00B", "a\x00b", "K", "k", "K", "KK", "Kk", "S", "ſ", "s", "ß", "SS", "ẞ", "I", "i", "İ", "ı", "Σ", "σ", "ς", "é", "e\u0301", "Σkς", "ςKΣ", "\xff", "\xc0", "�", "��", "\xf0\x9f", "\xed\xa0\x80", "𐐀", "𐐨"}
	var src strings.Builder
	src.WriteString(`package main
import "strings"
func check(a,b string,want bool)bool{
    return strings.EqualFold(a,b)==want
}
func main(){
`)
	for _, a := range values {
		for _, b := range values {
			fmt.Fprintf(&src, "if !check(%q,%q,%t){return}\n", a, b, strings.EqualFold(a, b))
		}
	}
	src.WriteString(`
    raw:=[]byte{0x6b,0xff}
    a:=string(raw)
    if strings.EqualFold("K�",a)&&strings.EqualFold(a,"K�"){println("ok")}
}`)
	write(t, dir, "main.go", src.String())
	checkProfiles(t, dir, "ok\n")
}

// Scan each byte pair and compare with the standard library. Exercise
// both instantiations of the generic word reader on unaligned prefixes,
// including the exact lengths where the ASCII path changes stride.
func TestUnicodeValidation(t *testing.T) {
	dir := setup(t)
	var src strings.Builder
	src.WriteString(`package main
import "unicode/utf8"
func mask(p []byte,s string)int{
    m:=0
    if utf8.Valid(p){m|=1}
    if utf8.ValidString(s){m|=2}
    if utf8.FullRune(p){m|=4}
    if utf8.FullRuneInString(s){m|=8}
    return m
}
func pair(a,b byte) int{
    raw:=[]byte{a,b}
    s:=string(raw)
    return mask(raw,s)
}
func check(s string,want int)bool{
    p:=make([]byte,len(s))
    copy(p,s)
    return mask(p,s)==want
}
func main(){
    var h uint64
    for i:=range 1<<16{h=h*1099511628211^uint64(pair(byte(i>>8),byte(i)))}
`)
	mask := func(s string) int {
		n := 0
		if utf8.ValidString(s) {
			n |= 3
		}
		if utf8.FullRuneInString(s) {
			n |= 12
		}
		return n
	}
	var h uint64
	for i := range 1 << 16 {
		h = h*1099511628211 ^ uint64(mask(string([]byte{byte(i >> 8), byte(i)})))
	}
	fmt.Fprintf(&src, "if h!=%d{return}\n", h)
	for _, n := range []int{0, 1, 7, 8, 9, 15, 16, 17, 31, 32, 33, 63, 64, 65, 127, 128, 256, 4097} {
		for _, suffix := range []string{"", "é", "π©K", "\x00\xff", "\xe0\x80\x81", "\xed\xa0\x80", "\xf0\x9f", "\xf4\x8f\xbf\xbf", "\xf4\x90\x80\x80", "界😀abc"} {
			s := strings.Repeat("a", n) + suffix
			fmt.Fprintf(&src, "if !check(%q,%d){return}\n", s, mask(s))
		}
	}
	src.WriteString(`println("ok")}`)
	write(t, dir, "main.go", src.String())
	checkProfiles(t, dir, "ok\n")
}

// Changing the case bit must not make punctuation equal. Invalid
// single bytes compare equal because each decodes to RuneError.
func TestEqualFoldBytes(t *testing.T) {
	dir := setup(t)
	var h uint64
	for i := range 1 << 16 {
		a, b := string([]byte{byte(i >> 8)}), string([]byte{byte(i)})
		h *= 1099511628211
		if strings.EqualFold(a, b) {
			h++
		}
	}
	write(t, dir, "main.go", fmt.Sprintf(`package main
import "strings"
func pair(a,b byte)bool{
    x:=[]byte{a}
    y:=[]byte{b}
    s:=string(x)
    t:=string(y)
    return strings.EqualFold(s,t)
}
func main(){
    var h uint64
    for i:=range 1<<16{
        h*=1099511628211
        if pair(byte(i>>8),byte(i)){h++}
    }
    if h==%d{println("ok")}
}`, h))
	checkProfiles(t, dir, "ok\n")
}
