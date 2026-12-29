// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

// Cross the ASCII boundary, every possible pair of bytes, invalid
// continuations, surrogate encodings, overlong forms and truncated tails.
// Compare byte offsets and decoded values against the library decoder.
func TestRuneRange(t *testing.T) {
	dir := setup(t)
	var data strings.Builder
	for i := range 1 << 16 {
		data.WriteByte(byte(i >> 8))
		data.WriteByte(byte(i))
		data.WriteByte(0xff)
	}
	data.WriteString("A\x00©€😀\uFFFD\U0010FFFF\xe0\x80\x81\xed\xa0\x80\xf0\x80\x80\x80\xf4\x90\x80\x80\xf0\x9f\x98")
	s := data.String()
	var h uint64
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		h = h*1099511628211 ^ uint64(i) ^ uint64(r)<<32 ^ uint64(s[i])<<24
		i += n
	}
	write(t, dir, "main.go", fmt.Sprintf(`package main
type Text string
func digest(s Text) uint64 {
	var h uint64
	for i,r:=range s {
		h=h*1099511628211 ^ uint64(i) ^ uint64(r)<<32 ^ uint64(s[i])<<24
	}
	return h
}
func main(){
	if digest("")==0 && digest(%q)==%d {println("ok")}
}`, s, h))
	checkProfiles(t, dir, "ok\n")
}

func TestRuneRangeSnapshot(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func step(count *int)string{*count++;return "abc"}
func walk(s string) int {
	total:=0
	for i,r:=range s {
		s=""
		total+=int(r)+i
	}
	return total
}
func check(s string)bool{
	x:=s+s
	var i int
	var r rune
	count:=0
	for i,r=range x{
		if i==0{continue}
		if r=='€'{count++}
		if i>4 {break}
	}
	if count!=2 || i!=5{return false}
	if len(x)<1{return false}
	a:=0
	for k:=range x[1:] {a+=k}
	return a==7
}
func main(){
	count:=0
	for range step(&count){}
	if count==1 && walk("ab")==196 && check("a€"){println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRuneRangeReject(t *testing.T) {
	for _, body := range []string{
		`for i:=range s{s="";_=s[i]}`,
		`for i:=range s{i++;_=s[i]}`,
		`for i:=range s{_=t[i]}`,
		`for i:=range s{_=s[i+1]}`,
		`x:=s+s;for range x{x=""}`,
	} {
		dir := setup(t)
		write(t, dir, "main.go", `package main
//go:noinline
func check(s,t string){`+body+`}
func main(){check("a","")}`)
		if out, err := build(t, dir); err != nil {
			t.Fatalf("ordinary: %v %s", err, out)
		}
		if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
			t.Fatalf("%s: %v %s", body, err, out)
		}
	}
}

// A future instrumentation counter would make the stock leaf unsuitable
// for independent workers. Exercise the check on the actual linked body.
func TestRuneDecoderDependency(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func main(){for _,r:=range "€" {if r==0 {println("bad")}}}`)
	src := filepath.Join(runtime.GOROOT(), "src", "runtime", "utf8.go")
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	const marker = "pos = k\n"
	if !strings.Contains(string(data), marker) {
		t.Fatal("review decoderune before updating the test")
	}
	body := strings.Replace(string(data), marker, "decodedPosition=k\n"+marker, 1)
	write(t, dir, "decoder.txt", body+"\nvar decodedPosition uint\n")
	cfg, err := json.Marshal(map[string]map[string]string{"Replace": {src: filepath.Join(dir, "decoder.txt")}})
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "overlay.json", string(cfg))
	out, err := build(t, dir, "-ownership", "-overlay="+filepath.Join(dir, "overlay.json"))
	if err == nil || !strings.Contains(out, "ownership:") || !strings.Contains(out, "runtime.decoderune") {
		t.Fatalf("decoder dependency: %v %s", err, out)
	}
}
