// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// Compare every encoded rune, including the surrogate range and one
// value outside each endpoint. Append malformed bytes separately:
// EncodeRune replaces invalid runes before casing can see them.
func TestUnicodeCase(t *testing.T) {
	var b strings.Builder
	for r := rune(-1); r <= utf8.MaxRune+1; r++ {
		b.WriteRune(r)
	}
	b.WriteString("\x00\xff\xc2X\xe2\x82\xf4\x90\x80\x80\x80")
	checksum := func(s string) uint64 {
		var h uint64
		for i := range len(s) {
			h = h*1000003 + uint64(s[i])
		}
		return h
	}
	s := b.String()
	dir := setup(t)
	write(t, dir, "main.go", fmt.Sprintf(`package main
import ("strings";"unicode/utf8")
func hash(s string)uint64{
	var h uint64
	for i:=range len(s){h=h*1000003+uint64(s[i])}
	return h
}
func appended()string{
	b:=make([]byte,0,1)
	for i:=range utf8.MaxRune+3{b=utf8.AppendRune(b,rune(i)-1)}
	b=append(b,"\x00\xff\xc2X\xe2\x82\xf4\x90\x80\x80\x80"...)
	return string(b)
}
func main(){
	a:=appended()
	if hash(a)!=%d{println("append");return}
	b:=make([]byte,0,4*(utf8.MaxRune+3))
	var buf [utf8.UTFMax]byte
	for i:=range utf8.MaxRune+3{
		n:=utf8.EncodeRune(buf[:],rune(i)-1)
		if 0<n && n<=len(buf){b=append(b,buf[:n]...)}
	}
	b=append(b,"\x00\xff\xc2X\xe2\x82\xf4\x90\x80\x80\x80"...)
	s:=string(b)
	if hash(s)!=%d{println("encode");return}
	l:=strings.ToLower(s)
	if hash(l)!=%d{println("lower");return}
	u:=strings.ToUpper(s)
	if hash(u)!=%d{println("upper");return}
	t:=strings.ToTitle(s)
	if hash(t)!=%d{println("title");return}
	println("ok")
}`, checksum(s), checksum(s), checksum(strings.ToLower(s)), checksum(strings.ToUpper(s)), checksum(strings.ToTitle(s))))
	checkProfiles(t, dir, "ok\n")
}
