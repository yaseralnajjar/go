// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"strings"
	"testing"
)

func TestDependencySlices(t *testing.T) {
	dir := setup(t)
	write(t, dir, "mid/mid.go", `package mid
import "slices"
func Find(x []int,k int)int{return slices.Index(x,k)}
`)
	const src = `package main
import (
	"example.org/check/mid"
	"slices"
)
func main(){
	var empty []int
	v:=make([]int,3)
	v[0]=4
	v[1]=9
	v[2]=4
	if !slices.Contains(empty,0) && slices.Contains([]int{4,0,9},9) &&
		!slices.Contains(v,0) && slices.Contains(v,4) && mid.Find(v,4)==0 && mid.Find(empty,0)==-1 {
		println("ok")
	}
}`
	write(t, dir, "main.go", src)
	checkProfiles(t, dir, "ok\n")
	// Insert references the generic overlaps helper, which uses unsafe.
	// Changing the requested roots must recompile the dependency.
	write(t, dir, "main.go", strings.Replace(src, "v[0]=4", "v=slices.Insert(v,1,4);v[0]=4", 1))
	rejectSelectedImport(t, dir)
	write(t, dir, "main.go", src)
	checkProfiles(t, dir, "ok\n")
}

func rejectSelectedImport(t *testing.T, dir string) {
	t.Helper()
	if out, err := build(t, dir); err != nil {
		t.Fatalf("ordinary build: %v %s", err, out)
	}
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, `ownership: import of "unsafe" is unsupported`) || strings.Contains(out, "internal compiler error") {
		t.Fatalf("expected unsafe import diagnostic: %v %s", err, out)
	}
}

func TestDependencySelectGenerics(t *testing.T) {
	dir := setup(t)
	write(t, dir, "log/log.go", `package log
func init(){println("start")}
func Word()int{return 2}`)
	write(t, dir, "leaf/safe.go", `package leaf
func Add[T ~int](x T)T{return step(x)}
func step[T ~int](x T)T{return x+1}
func init(){println("init")}`)
	const unused = `package leaf
import u "unsafe"
import "example.org/check/log"
func Size[T any](x T)int{return int(u.Sizeof(x))+log.Word()}
func next[T ~int](x T)int{return Size(x)}
`
	const src = `package main
import "example.org/check/leaf"
func main(){if leaf.Add(3)==4{println("pass")}}`
	write(t, dir, "leaf/unused.go", unused)
	write(t, dir, "main.go", src)
	checkProfiles(t, dir, "start\ninit\npass\n")
	write(t, dir, "main.go", strings.Replace(src, "leaf.Add(3)", "leaf.Size(3)", 1))
	rejectSelectedImport(t, dir)
	write(t, dir, "main.go", src)
	for _, tc := range []struct{ name, decl string }{
		{"init", "func init(){_=next(3)}"},
		{"var", "var x=next(4)"},
		{"method", "type S struct{};func(S)Size()int{return next(2)}"},
		{"constant", "const n=u.Sizeof(1)"},
		{"signature", "type S struct{p u.Pointer}"},
		{"closure", "func init(){f:=func(){_=next(1)};f()}"},
		{"folded", "func init(){if false{_=next(1)}}"},
	} {
		t.Run(tc.name, func(t *testing.T) { write(t, dir, "leaf/unused.go", unused+tc.decl); rejectSelectedImport(t, dir) })
	}
}

func TestOmittedGenericArchive(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	write(t, dir, "leaf.go", `package leaf
import "unsafe"
func Kept[T ~int](v T)T{return v+1}
func Omitted[T any](v T)uintptr{return unsafe.Sizeof(v)}`)
	write(t, dir, "roots", "ownershiproots Kept\n")
	write(t, dir, "imports", "packagefile leaf=leaf.a\n")
	must(goTool, "tool", "compile", "-complete", "-ownership", "-p", "leaf", "-importcfg", "roots", "-o", "leaf.a", "leaf.go")
	write(t, dir, "main.go", `package main
import "leaf"
func main(){_=leaf.Omitted(2)}`)
	if out, err := run(goTool, "tool", "compile", "-complete", "-ownership", "-p", "main", "-importcfg", "imports", "main.go"); err == nil || !strings.Contains(out, "undefined: leaf.Omitted") || strings.Contains(out, "internal compiler error") {
		t.Fatalf("omitted body was exported: %v %s", err, out)
	}
}
