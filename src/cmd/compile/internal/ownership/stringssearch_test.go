// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"strings"
	"testing"
)

func TestStringsSearch(t *testing.T) {
	// These distinct strings have the same 32-bit Rabin-Karp hash.
	const a, b = "\x49\x12\x59\xf4\xcf\x84", "\x2c\xc5\xb0\xcc\x51\xfd"
	long := strings.Repeat("x", 32)
	var src strings.Builder
	src.WriteString(`package main
import "strings"
//go:noinline
func match(s,t string, first,last,count,cmp int,prefix,suffix,contains bool,anyFirst,anyLast int,any bool) bool {
 return strings.Index(s,t)==first&&strings.LastIndex(s,t)==last&&strings.Count(s,t)==count&&strings.Compare(s,t)==cmp&&
  strings.HasPrefix(s,t)==prefix&&strings.HasSuffix(s,t)==suffix&&strings.Contains(s,t)==contains&&
  strings.IndexAny(s,t)==anyFirst&&strings.LastIndexAny(s,t)==anyLast&&strings.ContainsAny(s,t)==any
}
func main(){
`)
	for _, pair := range [][2]string{
		{"", ""}, {"", "x"}, {"a", ""}, {"a", "a"}, {"aaa", "aa"}, {"abababa", "aba"}, {"ab", "abc"},
		{"xxabc", "abc"}, {"\x00\xff\x00", "\x00"}, {"λ🙂λ", "🙂λ"}, {"🙂λ", "λx"},
		{"\xf0\x80\xff\xe1", ""}, {"\xe1�", "\xff"}, {"�", "\xe1"}, {"\x80\x81", "�"},
		{long + a, long + b}, {long + a + long + b, long + b},
		{strings.Repeat("a", 128) + "ba", "ba"}, {"ab" + strings.Repeat("a", 128), "ab"},
		{a, b}, {a + b, b}, {b + a, b}, {a + b + a, a}, {strings.Repeat("a", 129), strings.Repeat("a", 32)},
	} {
		s, sub := pair[0], pair[1]
		fmt.Fprintf(&src, "if !match(%q,%q,%d,%d,%d,%d,%t,%t,%t,%d,%d,%t){return}\n", s, sub,
			strings.Index(s, sub), strings.LastIndex(s, sub), strings.Count(s, sub), strings.Compare(s, sub),
			strings.HasPrefix(s, sub), strings.HasSuffix(s, sub), strings.Contains(s, sub),
			strings.IndexAny(s, sub), strings.LastIndexAny(s, sub), strings.ContainsAny(s, sub))
	}
	src.WriteString("println(\"ok\")}\n")
	dir := setup(t)
	write(t, dir, "main.go", src.String())
	checkProfiles(t, dir, "ok\n")
}

func TestStringsSearchSnapshot(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strings"
func main(){
 b:=make([]byte,512)
 for i:=range b{b[i]=byte(i)}
 s:=string(b)
 clear(b)
 for i:=range 256{
  if strings.IndexByte(s,byte(i))!=i||strings.LastIndexByte(s,byte(i))!=i+256{return}
 }
 if strings.IndexRune(s,'�')!=128||strings.IndexRune(s,-1)!=-1||strings.ContainsRune(s,0x110000){return}
 if strings.Index(s,s[253:258])==253&&strings.Count(s,s[:16])==2&&strings.ContainsRune(s,0){println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestStringsSearchWorkers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strings"
func worker(c chan int){
 c<-strings.Index("alpha beta","beta")
}
func main(){
 c:=make(chan int)
 go worker(c)
 go worker(c)
 a:=<-c
 b:=<-c
 if a+b==12{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// Compare the entire set of prefix/suffix pairs against the ordinary
// library. Use a compact checksum to keep the checked program small.
func TestStringSearchWindows(t *testing.T) {
	text := strings.Repeat("aa\xffλaba", 15) + strings.Repeat("a", 73) + "ba"
	var hash uint64
	for i := range len(text) {
		s := text[:i+1]
		for j := range len(text) {
			sub := text[j:]
			hash = hash*31 + uint64(strings.Index(s, sub)+1)
			hash = hash*31 + uint64(strings.LastIndex(s, sub)+1)
			hash = hash*31 + uint64(strings.Count(s, sub))
		}
	}
	dir := setup(t)
	write(t, dir, "main.go", fmt.Sprintf(`package main
import "strings"
//go:noinline
func checksum(text string)uint64{
 var h uint64
 for i:=range len(text){
  s:=text[:i+1]
  for j:=range len(text){
   sub:=text[j:]
   h=h*31+uint64(strings.Index(s,sub)+1)
   h=h*31+uint64(strings.LastIndex(s,sub)+1)
   h=h*31+uint64(strings.Count(s,sub))
  }
 }
 return h
}
func main(){if checksum(%q)==%d{println("ok")}}
`, text, hash))
	checkProfiles(t, dir, "ok\n")
}
