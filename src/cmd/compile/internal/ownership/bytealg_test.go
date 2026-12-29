// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// Compute each answer with the ordinary library. In particular,
// string(b) must preserve malformed UTF-8 and zero bytes verbatim.
func TestByteSearch(t *testing.T) {
	var src strings.Builder
	src.WriteString(`package main
import ("bytes";"unicode/utf8")
func match(a,b []byte,chars string,r rune,i,j,n,c,u,v,w,x,y,z int,
	eq,fold,has,pre,post,anyChar,hasRune bool)bool{
	return bytes.Index(a,b)==i && bytes.LastIndex(a,b)==j &&
		bytes.Count(a,b)==n && bytes.Compare(a,b)==c &&
		bytes.IndexByte(a,0)==u && bytes.LastIndexByte(a,0)==v &&
		bytes.IndexAny(a,chars)==w && bytes.LastIndexAny(a,chars)==x &&
		bytes.IndexRune(a,r)==y && utf8.RuneCount(a)==z &&
		bytes.Equal(a,b)==eq && bytes.EqualFold(a,b)==fold &&
		bytes.Contains(a,b)==has && bytes.HasPrefix(a,b)==pre &&
		bytes.HasSuffix(a,b)==post && bytes.ContainsAny(a,chars)==anyChar &&
		bytes.ContainsRune(a,r)==hasRune
}
func main(){
	var zero []byte
	if !bytes.Equal(zero,zero)||bytes.Compare(zero,zero)!=0||bytes.Count(zero,zero)!=1{return}
`)
	for _, p := range []struct {
		a, b string
		r    rune
	}{
		{"", "", 0}, {"a", "", 0}, {"", "a", 'a'}, {"aaaaa", "aa", 'a'},
		{"\x00x\x00", "\x00", 0}, {"ababa", "aba", 'b'},
		{"KΣ", "Kς", 'Σ'}, {"ΣK", "ςk", 'K'}, {"µ", "Μ", 'µ'}, {"ß", "SS", -1},
		{"\xff", "\xfe", utf8.RuneError}, {"�", "\xfe", utf8.RuneError},
		{"\x81\x80x\xc2", "�", utf8.RuneError},
		{"\xf0\x9f\x95", "", utf8.MaxRune + 1},
		{"🙂x🙂", "🙂", '🙂'}, {"\xffa\x00\xff", "\xff", 'a'},
		{strings.Repeat("a", 96) + "ba", "ba", 'b'},
		{strings.Repeat("xy", 65), strings.Repeat("xy", 17), 'y'},
		{strings.Repeat("X", 130), "y" + strings.Repeat("X", 31), 'x'},
	} {
		a, b := []byte(p.a), []byte(p.b)
		fmt.Fprintf(&src, "if !match(%#v,%#v,%q,%d,%d,%d,%d,%d,%d,%d,%d,%d,%d,%d,%t,%t,%t,%t,%t,%t,%t){return}\n",
			a, b, p.b, p.r, bytes.Index(a, b), bytes.LastIndex(a, b), bytes.Count(a, b), bytes.Compare(a, b),
			bytes.IndexByte(a, 0), bytes.LastIndexByte(a, 0), bytes.IndexAny(a, p.b), bytes.LastIndexAny(a, p.b), bytes.IndexRune(a, p.r), utf8.RuneCount(a),
			bytes.Equal(a, b), bytes.EqualFold(a, b), bytes.Contains(a, b), bytes.HasPrefix(a, b), bytes.HasSuffix(a, b), bytes.ContainsAny(a, p.b), bytes.ContainsRune(a, p.r))
	}
	src.WriteString("println(\"pass\")}\n")
	dir := setup(t)
	write(t, dir, "main.go", src.String())
	checkProfiles(t, dir, "pass\n")
}
