// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const appendLeaf = `package leaf
func Put(p []byte,x int)[]byte{
	if x==0{return append(p,byte(1))}
	return put(p,x)
}
func put(p []byte,x int)[]byte{
	switch x{
	case 1:return append(p,2,3)
	default:return append(p,4,5,6,7)
	}
}
`

func TestAppendWriter(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", appendLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	var b []byte
	for i:=range 3{b=leaf.Put(b,i)}
	if len(b)!=7{return}
	for i,v:=range b{if int(v)!=i+1{return}}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestAppendWriterRune(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "unicode/utf8"
func main(){
	buf:=make([]byte,0,1)
	buf=utf8.AppendRune(buf,'A')
	buf=utf8.AppendRune(buf,'ß')
	buf=utf8.AppendRune(buf,'届')
	buf=utf8.AppendRune(buf,'🕓')
	buf=utf8.AppendRune(buf,-1)
	buf=utf8.AppendRune(buf,0xd800)
	buf=utf8.AppendRune(buf,0x110000)
	s:=string(buf)
	if s=="Aß届🕓���"{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestAppendWriterReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"capacity", "b=leaf.Put(b,0);println(cap(b))"},
		{"slice beyond length", "b=leaf.Put(b,0);println(len(b[:2]))"},
		{"indirect", "f:=leaf.Put;b=f(b,0)"},
		{"discard", "leaf.Put(b,1)"},
		{"defer", "defer leaf.Put(b,1)"},
		{"goroutine", "go leaf.Put(b,1)"},
		{"new owner", "a:=leaf.Put(b,1);println(len(a))"},
		{"different owner", "var a []byte;a=leaf.Put(b,1);println(len(a))"},
		{"live view", "v:=b[:];b=leaf.Put(b,1);println(len(v))"},
		{"during range", "for range b{b=leaf.Put(b,1)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", appendLeaf)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\nfunc main(){b:=make([]byte,1,2);"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}

func TestAppendWriterArchive(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	tool := testenv.GoToolPath(t)
	write(t, dir, "leaf.go", `package leaf
func Put(p []uint64,v uint64)[]uint64{return append(p,1,2,v)}`)
	write(t, dir, "use.go", `package use
import "leaf"
func last()uint64{var b []uint64;b=leaf.Put(b,3);if len(b)==3{return b[2]};return 0}`)
	write(t, dir, "cfg", "packagefile leaf=fixture.a\n")
	must(tool, "tool", "compile", "-ownership", "-complete", "-pack", "-p", "leaf", "-o", "leaf.a", "leaf.go")
	archive, err := os.ReadFile(filepath.Join(dir, "leaf.a"))
	if err != nil {
		t.Fatal(err)
	}
	const proof = summaryPrefix + "\x02\x0c\x03\x00"
	if bytes.Count(archive, []byte(proof)) != 1 {
		t.Fatal("missing unique append summary")
	}
	for _, tc := range []struct{ name, wire, want string }{
		{"valid", proof, ""},
		{"zero", summaryPrefix + "\x02\x0c\x00\x00", "invalid append writer width"},
		{"oversized", summaryPrefix + "\x02\x0c\x11\x00", "invalid append writer signature"},
		{"shared", summaryPrefix + "\x02\x0c\x03\x01", "invalid append writer signature"},
		{"wrong parameter", summaryPrefix + "\x02\x0c\x03\x02", "invalid append writer signature"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "fixture.a", string(bytes.Replace(archive, []byte(proof), []byte(tc.wire), 1)))
			out, err := run(tool, "tool", "compile", "-ownership", "-complete", "-p", "use", "-importcfg", "cfg", "-o", "use.a", "use.go")
			if (err == nil) != (tc.want == "") || !strings.Contains(out, tc.want) {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}

func TestAppendWriterInputReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"length", "return append(p,byte(len(p)))"},
		{"element", "return append(p,p[0])"},
		{"projection", "return append(p,p[:]...)"},
		{"before", "p[0]++;return append(p,1)"},
		{"test", "if p==nil{return append(p,1)};return append(p,2)"},
		{"reorder", "return append(p,x,bump(&x))"},
		{"reassign", "p=nil;return append(p,1)"},
		{"early return", "if x>0{return p};return append(p,1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func bump(x *byte)byte{*x++;return *x}
func put(p []byte,x byte)[]byte{`+tc.body+`}
func main(){p:=make([]byte,1);p=put(p,1);println(len(p))}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}
