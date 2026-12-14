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

func TestPrefixByteOrder(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "app")
	for _, args := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		flags := append([]string{"build", "-o", exe}, args...)
		if out, err := testenv.Command(t, testenv.GoToolPath(t), append(flags, "cmd/compile/internal/ownership/testdata/prefix")...).CombinedOutput(); err != nil {
			t.Fatalf("build %v: %v %s", args, err, out)
		}
		if out, err := testenv.Command(t, exe).CombinedOutput(); err != nil || string(out) != "pass\n" {
			t.Fatalf("run %v: %v %q", args, err, out)
		}
	}
}

const prefixLeaf = `package leaf
//go:noinline
func Word(b []byte)uint16{
 _=b[1]
 return uint16(b[0])<<8|uint16(b[1])
}
//go:noinline
func Put(b []byte, v uint16){
 _=b[1]
 b[0]=byte(v>>8)
 b[1]=byte(v)
}
`

func TestPrefixContract(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", prefixLeaf)
	write(t, dir, "middle/m.go", `package middle
import "example.org/check/leaf"
func Load(b []byte)uint16{_=b[1];return leaf.Word(b)}
func Safe(b []byte)uint16{if len(b)<2{return 0};return leaf.Word(b)}`)
	write(t, dir, "main.go", `package main
import "example.org/check/middle"
import "example.org/check/leaf"
func main(){
 b:=make([]byte,4)
 leaf.Put(b[2:],42)
 if middle.Load(b[2:])==42&&middle.Safe(b[:1])==0&&middle.Safe(b[2:])==42&&leaf.Word([]byte{0,42})==42{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestPrefixContractReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"nil", "_=leaf.Word(nil)"},
		{"short literal", "_=leaf.Word([]byte{1})"},
		{"capacity", "b:=make([]byte,1,4);leaf.Put(b,42)"},
		{"resliced", "b:=make([]byte,2);b=b[:1];_=leaf.Word(b)"},
		{"shifted", "b:=make([]byte,2);_=leaf.Word(b[1:])"},
		{"conditional", "var b []byte;if ok {b=append(b,1,2)};_=leaf.Word(b)"},
		{"unrelated", "b:=make([]byte,2);var a []byte;if len(b)>=2{_=leaf.Word(a)}"},
		{"shortening loop", "b:=make([]byte,2);for range 2{_=leaf.Word(b);b=b[:1]}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", prefixLeaf)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\nfunc run(ok bool){"+tc.body+"}\nfunc main(){run(false)}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "cannot prove required slice length") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want length rejection: %v %s", err, out)
			}
		})
	}
}

func TestPrefixArchive(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	write(t, dir, "leaf.go", prefixLeaf)
	write(t, dir, "use.go", "package use\nimport \"leaf\"\nfunc Load()uint16{return leaf.Word([]byte{12,34})}")
	write(t, dir, "cfg", "packagefile leaf=fixture.a\n")
	must(goTool, "tool", "compile", "-ownership", "-complete", "-pack", "-p", "leaf", "-o", "leaf.a", "leaf.go")
	archive, err := os.ReadFile(filepath.Join(dir, "leaf.a"))
	if err != nil {
		t.Fatal(err)
	}
	const proof = summaryPrefix + "\x01\x04\x02\x00\x01"
	if bytes.Count(archive, []byte(proof)) != 1 {
		t.Fatal("missing unique minimum length record")
	}
	for _, tc := range []struct{ name, wire, want string }{
		{"valid", proof, ""},
		{"unknown order", summaryPrefix + "\x01\x04\x02\x03\x01", "invalid word order"},
		{"wrong width", summaryPrefix + "\x01\x04\x04\x02\x01", "result kind does not match signature"},
		{"writable", summaryPrefix + "\x01\x04\x02\x01\x00", "result kind does not match signature"},
		{"longer", summaryPrefix + "\x01\x04\x03\x00\x01", "cannot prove required slice length"},
		{"zero", summaryPrefix + "\x01\x04\x00\x00\x01", "invalid minimum slice length"},
		{"overlong", summaryPrefix + "\x01\x04\x82\x00\x00", "invalid minimum slice length"},
		{"old version", "GoOB\x14\x01\x04\x02\x00\x01", "missing ownership summary"},
		{"missing length", summaryPrefix + "\x01\x00\x02\x00\x01", "invalid bitmap length"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "fixture.a", string(bytes.Replace(archive, []byte(proof), []byte(tc.wire), 1)))
			out, err := run(goTool, "tool", "compile", "-complete", "-ownership", "-p", "use", "-importcfg", "cfg", "-o", "use.a", "use.go")
			if (err == nil) != (tc.want == "") || !strings.Contains(out, tc.want) {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}

const prefixMethods = `package leaf
type order struct{}
var Order order
func (order) Word(b []byte)uint16{
 _=b[1]
 return uint16(b[0])<<8|uint16(b[1])
}
func (order) Put(b []byte,n uint16){
 _=b[1]
 b[0]=byte(n>>8);b[1]=byte(n)
}
func (order) Arbitrary(b []byte)int{return len(b)}
`

func TestPrefixMethod(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", prefixMethods)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 b:=make([]byte,2)
 leaf.Order.Put(b,0x1234)
 if leaf.Order.Arbitrary(nil)==0&&leaf.Order.Word(b)==0x1234&&leaf.Order.Word([]byte{0,42})==42{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}
func TestPrefixMethodReject(t *testing.T) {
	for _, tc := range []struct{ name, stmt string }{
		{"short", "_=leaf.Order.Word([]byte{1})"},
		{"wrong argument", "leaf.Order.Put(nil,65535)"},
		{"alias", "p:=&leaf.Order;_=p.Word([]byte{0,1})"},
		{"function value", "f:=leaf.Order.Word;_=f(nil)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", prefixMethods)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\nfunc main(){"+tc.stmt+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}
