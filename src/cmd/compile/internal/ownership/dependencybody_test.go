// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// Reuse the same cache while changing which caller can reach an
// unsupported leaf. All packages still initialize in dependency order.
func TestDependencyBodyRoots(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func init(){println("leaf")}
func Value()int{return 42}
func Bad()int{m:=make(map[float64]int);m[0]=1;return m[0]}
`)
	const bridge = `package bridge
import alias "example.org/check/leaf"
func init(){println("bridge")}
func Read()int{return helper()}
func BadPath()int{return hidden()}
func hidden()int{return alias.Bad()}
`
	write(t, dir, "bridge/bridge.go", bridge)
	write(t, dir, "bridge/other.go", `package bridge
import . "example.org/check/leaf"
func helper()int{return Value()}
`)
	selectRoot := func(name string) {
		write(t, dir, "main.go", `package main
import "example.org/check/bridge"
func main(){if bridge.`+name+`() == 42 {println("pass")}}
`)
	}
	const want = "leaf\nbridge\npass\n"
	selectRoot("Read")
	checkProfiles(t, dir, want)
	selectRoot("BadPath")
	rejectProfilesWith(t, dir, "leaf/leaf.go:")
	selectRoot("Read")
	checkProfiles(t, dir, want)
	for _, decl := range []string{"func init(){hidden()}", "var startup=hidden()", "func init(){f:=hidden;println(f())}"} {
		write(t, dir, "bridge/bridge.go", bridge+decl)
		rejectProfilesWith(t, dir, "leaf/leaf.go:")
	}
}

// The type checker still visits the body of Hidden. Dependencies that
// omit whole declarations must supply every signature needed there.
func TestDependencySignatures(t *testing.T) {
	for _, tc := range []struct{ name, alias, call string }{
		{"qualified", "", "leaf.Value"},
		{"renamed", "dep", "dep.Value"},
		{"dot", ".", "Value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
import "unsafe"
func Value[T ~int](x T) T { return x }
func Unused(p *int) unsafe.Pointer { return unsafe.Pointer(p) }
`)
			write(t, dir, "bridge/bridge.go", `package bridge
import `+tc.alias+` "example.org/check/leaf"
func Live()int{return 42}
func Hidden()int{return `+tc.call+`(1)}
`)
			write(t, dir, "main.go", `package main
import "example.org/check/bridge"
func main(){println(bridge.Live())}
`)
			checkProfiles(t, dir, "42\n")
		})
	}
}

// A selector in an unused private method does not require code in the
// next package. Selecting that method must invalidate the old archive
// and check the now reachable leaf, even with an unchanged signature.
func TestDependencyPrivateMethods(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func init(){println("leaf")}
func Value()int{return 42}
func Bad()int{m:=make(map[float64]int);m[0]=1;return m[0]}
`)
	write(t, dir, "bridge/bridge.go", `package bridge
import "example.org/check/leaf"
type data int
func (d data) hidden() int{return leaf.Bad()}
func (d *data) call() int{return d.hidden()}
func Read()int{return leaf.Value()}
func Other()int{var d data;return d.call()}
`)
	choose := func(which string) {
		write(t, dir, "main.go", `package main
import "example.org/check/bridge"
func main(){println(bridge.`+which+`())}
`)
	}
	choose("Read")
	checkProfiles(t, dir, "leaf\n42\n")
	choose("Other")
	rejectProfilesWith(t, dir, "leaf/leaf.go:")
	choose("Read")
	checkProfiles(t, dir, "leaf\n42\n")
}

// Choosing an exported method activates dependencies through a private
// method. Switching back must not reuse the expanded archive.
func TestDependencyExportedMethods(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func init(){println("leaf")}
func Value()int{return 42}
func Unsupported()int{m:=make(map[float64]int);m[0]=1;return m[0]}
`)
	write(t, dir, "bridge/bridge.go", `package bridge
import "example.org/check/leaf"
type Data int
func(d Data) Read()int{return leaf.Value()}
func(d Data) unused()int{return leaf.Unsupported()}
func(d Data) ReadOther()int{return d.unused()}
`)
	choose := func(method string) {
		write(t, dir, "main.go", `package main
import "example.org/check/bridge"
func main(){var d bridge.Data;println(d.`+method+`())}
`)
	}
	choose("Read")
	checkProfiles(t, dir, "leaf\n42\n")
	choose("ReadOther")
	rejectProfilesWith(t, dir, "leaf/leaf.go:")
	choose("Read")
	checkProfiles(t, dir, "leaf\n42\n")
}

// Build tag selection precedes reachability. A tagged file still
// needs all its types and initializers, but a reference in an unused
// declaration should not force an unrelated package body into a build.
func TestDependencyBodySelection(t *testing.T) {
	for _, tc := range []struct{ name, body, live, unsupported string }{
		{"tagged", `//go:build linux

package bridge
import "example.org/check/leaf"
func Read()int{return leaf.Answer()}
func Hidden()int{return leaf.Other()}`, "bridge.Read()", "bridge.Hidden()"},
		{"method", `package bridge
import "example.org/check/leaf"
type T int
func Read()int{return leaf.Other()}
func(T)Read()int{return leaf.Answer()}
func Use()int{return T(0).Read()}`, "bridge.Use()", "bridge.Read()"},
		{"function", `package bridge
import "example.org/check/leaf"
type T int
func Read()int{return leaf.Answer()}
func(T)Read()int{return leaf.Other()}`, "bridge.Read()", "bridge.T(0).Read()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
func init(){println("init")}
func Answer()int{return 42}
func Other()int{m:=make(map[float64]int);m[0]=1;return m[0]}`)
			write(t, dir, "bridge/bridge.go", tc.body)
			main := func(expr string) {
				write(t, dir, "main.go", `package main
import "example.org/check/bridge"
func main(){println(`+expr+`)}`)
			}
			main(tc.live)
			checkProfiles(t, dir, "init\n42\n")
			main(tc.unsupported)
			rejectProfiles(t, dir)
			main(tc.live)
			compareOutputs(t, dir, "init\n42\n")
		})
	}
}

// Method selection must agree before serialization and after reading
// typed IR. An unselected unsafe import exercises the first walk. An
// unsupported map with no imports exercises just the second.
func TestDependencyInterfaceSignatures(t *testing.T) {
	for _, tc := range []struct{ name, extra, body, diagnostic string }{
		{"import", `import "unsafe"`, "return int(unsafe.Sizeof(i))", `import of "unsafe" is unsupported`},
		{"body", "", "m:=make(map[float64]int);m[0]=i;return m[0]", "leaf/leaf.go:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", "package leaf\n"+tc.extra+`
type First interface{ Get() int }
type Second interface{ Get(int) int }
type Number int
func (n Number) Get() int { return int(n) }
type Other int
func (Other) Get(i int) int { `+tc.body+` }
func Value() int { var v First=Number(42);return v.Get() }
func Next() int { var v Second=Other(0);return v.Get(7) }
`)
			choose := func(expr string) {
				write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){println(`+expr+`)}
`)
			}
			choose("leaf.Value()")
			checkProfiles(t, dir, "42\n")
			// The first selection must not hide the second. Restore
			// the original roots using the same build cache.
			for _, expr := range []string{"leaf.Value()+leaf.Next()", "leaf.Next()+leaf.Value()", "leaf.Next()"} {
				choose(expr)
				rejectProfilesWith(t, dir, tc.diagnostic)
			}
			choose("leaf.Value()")
			checkProfiles(t, dir, "42\n")
		})
	}
}

// The name, parameter and result types, and variadic bit all matter.
// A compatible candidate remains live even if the current call uses a
// different concrete receiver. The alias has the same Go type as int.
func TestDependencyInterfaceIdentity(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){println(leaf.Value())}
`)
	const left = `package leaf
import "unsafe"
type A = int
type B int
type First interface { Get(int) int }
type Number int
func(n Number) Get(v A) int { return int(n)+v }
func Value() int { var v First=Number(40);return v.Get(2) }
type Other int
func(Other) Get`
	for _, sig := range []string{"(B) int", "(int) B", "(...int) int", "([]int) int", "(int,int) int"} {
		write(t, dir, "leaf/leaf.go", left+sig+"{_ = unsafe.Sizeof(0);return 0}")
		checkProfiles(t, dir, "42\n")
	}
	write(t, dir, "leaf/leaf.go", left+"(A) int{return int(unsafe.Sizeof(0))}")
	rejectProfilesWith(t, dir, `import of "unsafe" is unsupported`)
}
