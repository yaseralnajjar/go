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

const rangeLeaf = `package leaf
func Encode(n uint64,base int)string {
 if base<2||base>512 {panic("invalid base")}
 b:=make([]byte,1)
 b[0]=byte(n%uint64(base))
 return string(b)
}
`

func TestForwardInterval(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", rangeLeaf)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Relay(base int, n uint64) string{return leaf.Encode(n,base)}
func Narrow(base int, n uint64) string{
 if base<10||base>16{panic("invalid base")}
 return Relay(base,n)
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/mid"
func main(){
 x:=512
 a:=mid.Relay(x,577)
 b:=mid.Relay(2,3)
 c:=mid.Narrow(16,66)
 if a=="A" && b=="\x01" && c=="\x02" {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRejectInterval(t *testing.T) {
	for _, tc := range []struct{ name, extra, body, want string }{
		{"below", "", "println(leaf.Encode(7,1))", "cannot prove required integer"},
		{"above", "", "println(leaf.Encode(7,513))", "cannot prove required integer"},
		{"negative", "", "println(leaf.Encode(7,-1))", "cannot prove required integer"},
		{"zero", "", "var b int; println(leaf.Encode(7,b))", "cannot prove required integer"},
		{"changed", "", "b:=36;b=1;println(leaf.Encode(7,b))", "cannot prove required integer"},
		{"dynamic", "func use(b int){println(leaf.Encode(7,b))}", "use(3)", "cannot prove required integer"},
		{"weaker", `func use(b int)string{if b<1||b>36{panic("bad")};return leaf.Encode(7,b)}`, "println(use(3))", "cannot prove required integer"},
		{"indirect", "", "f:=leaf.Encode;println(f(7,2))", "ownership:"},
		{"deferred", "", "defer leaf.Encode(7,2)", "ownership:"},
		{"truncated", `func use(b int)string{if b<2||b>512{panic("bad")};v:=make([]byte,1);v[0]=7%byte(b);return string(v)}`, "println(leaf.Encode(7,2));println(use(256))", "panicdivide"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", rangeLeaf)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\n"+tc.extra+"\nfunc main(){"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}

func TestIntervalRecord(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	write(t, dir, "leaf.go", rangeLeaf)
	write(t, dir, "use.go", "package use\nimport \"leaf\"\nfunc F()string{return leaf.Encode(43,2)}")
	write(t, dir, "cfg", "packagefile leaf=fixture.a\n")
	must(goTool, "tool", "compile", "-ownership", "-complete", "-pack", "-p", "leaf", "-o", "leaf.a", "leaf.go")
	data, err := os.ReadFile(filepath.Join(dir, "leaf.a"))
	if err != nil {
		t.Fatal(err)
	}
	const head = summaryPrefix + "\x02\x07"
	const proof = head + "\x01\x02\x80\x04\x00"
	if bytes.Count(data, []byte(proof)) != 1 {
		t.Fatal("missing unique interval")
	}
	for _, tc := range []struct{ name, tail, want string }{
		{"valid", "\x01\x02\x80\x04\x00", ""},
		{"missing formal", "\x02\x02\x80\x04\x00", "invalid integer parameter interval"},
		{"wrong type", "\x00\x02\x80\x04\x00", "result kind does not match signature"},
		{"zero", "\x01\x00\x80\x04\x00", "invalid integer parameter interval"},
		{"reversed", "\x01\x80\x04\x02\x00", "invalid integer parameter interval"},
		{"overlong", "\x01\x02\x88\x00\x00", "invalid integer parameter interval"},
		{"stronger", "\x01\x03\x80\x04\x00", "cannot prove required integer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "fixture.a", string(bytes.Replace(data, []byte(proof), []byte(head+tc.tail), 1)))
			out, err := run(goTool, "tool", "compile", "-complete", "-ownership", "-p", "use", "-importcfg", "cfg", "-o", "use.a", "use.go")
			if (err == nil) != (tc.want == "") || !strings.Contains(out, tc.want) {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}
