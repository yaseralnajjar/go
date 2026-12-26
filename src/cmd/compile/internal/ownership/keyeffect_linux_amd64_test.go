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

// A deferred writer inserts a key just before a deferred reader sees
// it. Both defers must run before either the table or its key is freed.
func TestRetainedKeyUnwind(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "ops/ops.go", `package ops
import "example.org/check/leaf"
func Save(m map[*leaf.Page]int,p *leaf.Page){m[p]=p[0]}
func Read(m map[*leaf.Page]int,p *leaf.Page){
 if m[p]==42 && p[0]==42{println("pass")}
}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
import "example.org/check/ops"
func use(p *leaf.Page,fail bool){
 m:=make(map[*leaf.Page]int)
 defer ops.Read(m,p)
 defer ops.Save(m,p)
 if fail{panic(1)}
}
func main(){
 p:=leaf.New(42)
 defer func(){if recover()!=nil{println("pass")}}()
 use(p,false)
 use(p,true)
 println("wrong")
}
`)
	compareOutputs(t, dir, "pass\npass\npass\n")
	checkUnwindTrace(t, dir, "1 write write write -1")
}

// Changing which key is retained invalidates a caller even if the
// type and the read-only bitmap are unchanged.
func TestRetainedKeyArchive(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	tool := testenv.GoToolPath(t)
	compile := func(k string) {
		write(t, dir, "leaf.go", `package leaf
//go:noinline
func Save(m map[*int]int,p,q *int){m[`+k+`]=*p+*q}
`)
		must(tool, "tool", "compile", "-complete", "-pack", "-ownership", "-p", "leaf", "-o", "leaf.a", "leaf.go")
	}
	compile("p")
	cfg := must(tool, "list", "-export", "-deps", "-tags=goownership", "-f", "{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}", "runtime")
	write(t, dir, "importcfg", cfg+"packagefile leaf=leaf.a\n")
	write(t, dir, "main.go", `package main
import "leaf"
func fresh()*int{return new(int)}
func use(p *int){
 m:=make(map[*int]int)
 q:=fresh()
 *q=42
 leaf.Save(m,p,q)
 println(m[p])
}
func main(){use(fresh())}
`)
	args := []string{"tool", "compile", "-complete", "-pack", "-ownership", "-p", "main", "-importcfg", "importcfg", "-o", "main.a", "main.go"}
	must(tool, args...)
	link := []string{"tool", "link", "-linkmode=internal", "-importcfg", "importcfg", "-o", "app", "main.a"}
	must(tool, link...)
	if out := must(filepath.Join(dir, "app")); out != "42\n" {
		t.Fatalf("control: %q", out)
	}
	obj, err := os.ReadFile(filepath.Join(dir, "leaf.a"))
	if err != nil {
		t.Fatal(err)
	}
	want := []byte(summaryPrefix + "\x03\x00\x06\x01\x00\x01\x01")
	if bytes.Count(obj, want) != 1 {
		t.Fatal("missing unique pointer-key effect")
	}
	compile("q")
	if out, err := run(tool, link...); err == nil || !strings.Contains(out, "fingerprint mismatch") {
		t.Fatalf("stale caller: %v\n%s", err, out)
	}
	if err := os.Remove(filepath.Join(dir, "main.a")); err != nil {
		t.Fatal(err)
	}
	reject := func(diagnostic string) {
		t.Helper()
		out, err := run(tool, args...)
		if err == nil || !strings.Contains(out, diagnostic) || strings.Contains(out, "internal compiler error") {
			t.Fatalf("want %q, got %v\n%s", diagnostic, err, out)
		}
		if _, err := os.Stat(filepath.Join(dir, "main.a")); !os.IsNotExist(err) {
			t.Fatalf("unexpected object: %v", err)
		}
	}
	reject("must outlive its map")
	for _, tc := range []struct{ tail, diagnostic string }{
		{"\x07\x01\x00\x01\x01", "invalid pointer-key map effects"},
		{"\x06\x01\x00\x02\x01", "invalid retained key count"},
		{"\x06\x01\x00\x01\x00", "invalid retained key index"},
		{"\x06\x01\x00\x01\x03", "invalid retained key index"},
		{"\x06\x01\x00\x00\x01", "trailing pointer-key map effects"},
	} {
		modified := bytes.Replace(obj, want, []byte(summaryPrefix+"\x03\x00"+tc.tail), 1)
		refreshExportFingerprint(t, modified)
		write(t, dir, "leaf.a", string(modified))
		reject(tc.diagnostic)
	}
}

// The same frame owns both the table and its key. Each invocation
// releases its own page after replay and before its caller resumes.
func TestLocalIdentityUnwind(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary+`
func Save(m map[*Page]int,p *Page){m[p]=p[0]}
func Read(m map[*Page]int,p *Page){if m[p]==42 && p[0]==42 {println("pass")}}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func use(fail bool){
 p:=leaf.New(42)
 m:=make(map[*leaf.Page]int)
 defer leaf.Read(m,p)
 defer leaf.Save(m,p)
 if fail{panic(1)}
}
func main(){
 defer func(){if recover()!=nil{println("pass")}}()
 use(false)
 use(true)
 println("wrong")
}`)
	compareOutputs(t, dir, "pass\npass\npass\n")
	checkUnwindTrace(t, dir, "1 write -1 2 write -2 write")
}
