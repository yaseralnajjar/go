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
		{"method", "type S struct{};func(S)Size()int{return next(2)};func init(){_=S{}.Size()}"},
		{"method signature", "type S int;func(S)Size(u.Pointer)int{return 1}"},
		{"method generic", "type S[T any] int;func(S[T])Size()int{return next(1)}"},
		{"interface", "type S int;func(S)Size()int{return next(2)};func init(){var x interface{Size()int}=S(0);_=x.Size()}"},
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

const methodImport = `package leaf
import "unsafe"
type N int
func (n N) Sum()int{return size(n)}
func (n N) Read()int{return int(n)}
func size[T any](v T)int{return int(unsafe.Sizeof(v))}
func Sum()int{return 42}
`

func TestDependencyMethodImport(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", methodImport)
	const src = `package main
import lib "example.org/check/leaf"
type T = lib.N
func main(){if lib.Sum()==42 && read(4)==4{println("ok")}}`
	write(t, dir, "main.go", src)
	const read = "package main; func read(n T)int{return n.Read()}"
	write(t, dir, "read.go", read)
	checkProfiles(t, dir, "ok\n")
	// The selector spelling in main.go is unchanged. A package function
	// and a method of the same name have different reachability.
	write(t, dir, "read.go", strings.Replace(read, "n.Read()", "n.Sum()", 1))
	rejectSelectedImport(t, dir)
	write(t, dir, "read.go", read)
	write(t, dir, "main.go", src+"\nfunc shadow(lib T)int{return lib.Sum()}")
	rejectSelectedImport(t, dir)
	write(t, dir, "main.go", src)
	checkProfiles(t, dir, "ok\n")
}

func TestOmittedMethodSignature(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	write(t, dir, "leaf.go", methodImport)
	write(t, dir, "roots", "ownershiproots .Read Sum\n")
	write(t, dir, "cfg", "packagefile leaf=leaf.a\n")
	must(goTool, "tool", "compile", "-complete", "-ownership", "-pack", "-p", "leaf", "-importcfg", "roots", "-o", "leaf.a", "leaf.go")
	args := []string{"tool", "compile", "-complete", "-ownership", "-p", "user", "-importcfg", "cfg", "-o", "user.a", "user.go"}
	// Preserve the method for type checking, without emitting a body,
	// a wrapper or evidence that a checked call would be valid.
	const src = `package user
import "leaf"
type I interface{Sum() int}
func verify[T I]() {}
func F()int{verify[leaf.N]();return leaf.N(3).Read()}`
	write(t, dir, "user.go", src)
	must(goTool, args...)
	write(t, dir, "user.go", strings.Replace(src, ".Read()", ".Sum()", 1))
	if out, err := run(goTool, args...); err == nil || !strings.Contains(out, "missing ownership summary") || strings.Contains(out, "internal compiler error") {
		t.Fatalf("omitted method: %v %s", err, out)
	}
}

func TestOmittedFunctionSignature(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	tool := testenv.GoToolPath(t)
	write(t, dir, "leaf.go", `package leaf
import "unsafe"
func Size(x int) uintptr {return unsafe.Sizeof(x)}
func Keep(x int) int{return x}
`)
	write(t, dir, "roots", "ownershiproots Keep @Size\n")
	write(t, dir, "cfg", "packagefile leaf=leaf.a\n")
	must(tool, "tool", "compile", "-complete", "-ownership", "-pack", "-p", "leaf", "-importcfg", "roots", "-o", "leaf.a", "leaf.go")
	if nm := must(tool, "tool", "nm", "leaf.a"); strings.Contains(nm, "leaf.Size") || !strings.Contains(nm, "leaf.Keep") {
		t.Fatalf("unexpected code in archive:\n%s", nm)
	}
	// The declaration is exported and its signature participates in
	// type checking. It must never authorize code generation.
	args := []string{"tool", "compile", "-complete", "-ownership", "-p", "user", "-importcfg", "cfg", "-o", "user.a", "user.go"}
	for _, tc := range []struct{ call, want string }{
		{"leaf.Size(false)", "cannot use"},
		{"leaf.Size(0)", "missing ownership summary"},
	} {
		write(t, dir, "user.go", "package user\nimport \"leaf\"\nfunc F()uintptr{return "+tc.call+"}")
		if out, err := run(tool, args...); err == nil || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
			t.Fatalf("%s: expected %q, got %v %s", tc.call, tc.want, err, out)
		}
	}
}

// Re-exporting a receiver and a generic body must not turn an omitted
// declaration into a checked method or function.
func TestTransitiveOmittedContracts(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	tool := testenv.GoToolPath(t)
	write(t, dir, "leaf.go", methodImport+`
func Size(x int)int{return int(unsafe.Sizeof(x))}
`)
	write(t, dir, "roots", "ownershiproots .Read Sum @Size\n")
	write(t, dir, "bridge.go", `package bridge
import "leaf"
func Get()leaf.N{return 3}
func Size[T ~int](x T)int{return leaf.Size(int(x))}
func Sum[T ~int](x T)int{return int(x)+leaf.Sum()}`)
	write(t, dir, "leaf.cfg", "packagefile leaf=leaf.a\n")
	write(t, dir, "bridge.cfg", "packagefile bridge=bridge.a\npackagefile leaf=leaf.a\n")
	args := func(pkg, cfg string) []string {
		return []string{"tool", "compile", "-complete", "-ownership", "-pack", "-p", pkg, "-importcfg", cfg, "-o", pkg + ".a", pkg + ".go"}
	}
	must(tool, args("leaf", "roots")...)
	must(tool, args("bridge", "leaf.cfg")...)
	const src = `package user
import "bridge"
func Call()int{return `
	write(t, dir, "user.go", src+"bridge.Get().Read()+bridge.Sum(0)}")
	must(tool, args("user", "bridge.cfg")...)
	for _, call := range []string{"bridge.Get().Sum()", "bridge.Size(1)"} {
		write(t, dir, "user.go", src+call+"}")
		out, err := run(tool, args("user", "bridge.cfg")...)
		if err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
			t.Errorf("%s: expected ownership rejection, got %v %s", call, err, out)
		}
	}
}
