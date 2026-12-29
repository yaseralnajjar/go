// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"strings"
	"testing"
)

// Use a pointer alias in the negative controls. An opaque struct
// field alone is legal even in a checked executable dependency.
func TestOwnershipTypeOnly(t *testing.T) {
	dir := setup(t)
	const leaf = `package leaf
import "unsafe"
type Address = unsafe.Pointer
type Header struct{ Data Address }
func Read(p *int) int {return *p}
`
	write(t, dir, "leaf/leaf.go", leaf)
	write(t, dir, "via/via.go", `package via
import "example.org/check/leaf"
func Value(p *int) int{return leaf.Read(p)}`)
	const bridge = `package bridge
import x "example.org/check/via"
func Size(p *int) int {return x.Value(p)}
func Read[T ~int](p *T) T {return *p}
`
	write(t, dir, "bridge/bridge.go", bridge)
	// The signature of Size is still required for checking unused code.
	write(t, dir, "api/api.go", `package api
import "example.org/check/bridge"
func Read(p *int)int{return bridge.Read(p)}
func Size(p *int)int{return bridge.Size(p)}`)
	const main = `package main
import "example.org/check/api"
func main(){v:=42;println(api.Read(&v))}`
	write(t, dir, "main.go", main)
	checkProfiles(t, dir, "42\n")
	// Static package data alone creates no executable dependency.
	// Change only the initializer to make the same import live.
	write(t, dir, "leaf/leaf.go", leaf+`
var A,B = 1<<10, -2
var Log = func(){println(A+B)}
`)
	checkProfiles(t, dir, "42\n")
	write(t, dir, "leaf/leaf.go", leaf+`
var A,B = 1<<10, func() int {println(7);return -2}()
`)
	rejectSelectedImport(t, dir)
	write(t, dir, "leaf/leaf.go", leaf)
	// Reuse the cache across changes to the live set and the init graph.
	write(t, dir, "main.go", strings.Replace(main, "api.Read", "api.Size", 1))
	rejectSelectedImport(t, dir)
	write(t, dir, "main.go", main)
	write(t, dir, "leaf/leaf.go", leaf+"func init(){println(7)}")
	rejectSelectedImport(t, dir)
	write(t, dir, "leaf/leaf.go", `package leaf
func Read(p *int)int{return *p}
func start() int {println(7);return 7}
var N=start()`)
	checkProfiles(t, dir, "7\n42\n")
	write(t, dir, "leaf/leaf.go", leaf)
	write(t, dir, "bridge/bridge.go", bridge+"func init(){v:=1;println(x.Value(&v))}")
	rejectSelectedImport(t, dir)
	write(t, dir, "bridge/bridge.go", bridge)
	checkProfiles(t, dir, "42\n")
}

// Supply an incorrect driver classification deliberately. Even a folded
// reference or an indirect init task must prevent removal.
func TestTypeOnlyImportProof(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	tool := testenv.GoToolPath(t)
	write(t, dir, "leaf.go", `package leaf
const Size = 8
type T int
func Read()int{return 42}`)
	must(tool, "tool", "compile", "-p", "leaf", "-pack", "-o", "leaf.a", "leaf.go")
	write(t, dir, "cfg", "packagefile leaf=leaf.a\nownershiproots F\nownershiptypeonly leaf\n")
	check := func(src, want string) {
		t.Helper()
		write(t, dir, "use.go", "package use\n"+src)
		out, err := run(tool, "tool", "compile", "-complete", "-p", "use", "-ownership", "-importcfg", "cfg", "-o", "use.a", "use.go")
		if err == nil || !strings.Contains(out, "ownership: type-only import") || !strings.Contains(out, want) || strings.Contains(out, "internal compiler error") {
			t.Fatalf("%s: want %q, got %v %s", src, want, err, out)
		}
	}
	for _, src := range []string{
		`import "leaf";func F()int{return leaf.Read()}`,
		`import "leaf";func F()int{return leaf.Size}`,
		`import "leaf";func F(p leaf.T){}`,
		`import "leaf";func F(){if false{leaf.Read()}}`,
		`import "leaf";type M int;func (M) Read()leaf.T{return 0}`,
		`import "leaf";func F[T ~int]()int{return leaf.Read()}`,
		`import _ "leaf"`,
		`import . "leaf";func F()int{return Size}`,
	} {
		check(src, "retained declaration")
	}
	write(t, dir, "init.go", `package start;func init(){println(7)}`)
	must(tool, "tool", "compile", "-p", "start", "-pack", "-o", "start.a", "init.go")
	write(t, dir, "start.cfg", "packagefile start=start.a\n")
	write(t, dir, "leaf.go", `package leaf;import _ "start";func Read()int{return 42}`)
	must(tool, "tool", "compile", "-p", "leaf", "-pack", "-importcfg", "start.cfg", "-o", "leaf.a", "leaf.go")
	check(`import "leaf";func Unused()int{return leaf.Read()}`, "requires initialization")
}

// The checked package needs Read, but the two generic bodies leading to
// native access are otherwise unreferenced. Keep the import whenever a
// real instantiation, a signature request or initialization requires it.
func TestGenericDependencyGraph(t *testing.T) {
	dir := setup(t)
	const leaf = `package leaf
import "unsafe"
type Address = unsafe.Pointer
type Header struct{ Data Address }
func Double(n int)int{return n*2}
`
	const api = `package api
import "example.org/check/leaf"
func Read[T ~int](p *T)T{return *p}
func Double[T ~int](p *T)T{return inner(p)}
func inner[T ~int](p *T)T{return T(leaf.Double(int(*p)))}
`
	const main = `package main
import "example.org/check/api"
func main(){n:=42;println(api.Read(&n))}`
	write(t, dir, "leaf/leaf.go", leaf)
	write(t, dir, "api/api.go", api)
	write(t, dir, "main.go", main)
	checkProfiles(t, dir, "42\n")

	write(t, dir, "main.go", strings.Replace(main, "api.Read", "api.Double", 1))
	rejectSelectedImport(t, dir)
	write(t, dir, "main.go", main)
	write(t, dir, "api/api.go", api+"var fn=Double[int]")
	rejectSelectedImport(t, dir)
	write(t, dir, "api/api.go", api)
	write(t, dir, "leaf/leaf.go", leaf+"func init(){println(10)}")
	rejectSelectedImport(t, dir)
	write(t, dir, "leaf/leaf.go", leaf)

	// Even an unused importer body has to type-check its generic
	// instance. A signature request must keep the instantiated body.
	write(t, dir, "bridge/bridge.go", `package bridge
import "example.org/check/api"
func Read(p *int)int{return api.Read(p)}
func Unused(p *int)int{return api.Double(p)}`)
	write(t, dir, "main.go", strings.ReplaceAll(main, "api", "bridge"))
	rejectSelectedImport(t, dir)
	write(t, dir, "main.go", main)
	checkProfiles(t, dir, "42\n")
}

// A dependency can contribute an entire family of parameter, result
// and constraint types without supplying executable code. Removing the
// last user of the signature must invalidate earlier build decisions.
func TestSignatureDependencyGraph(t *testing.T) {
	dir := setup(t)
	const leaf = `package leaf
import "unsafe"
type Header struct{ Data unsafe.Pointer }
func Inspect(h *Header) int {return int(unsafe.Sizeof(*h))}
`
	const bridge = `package bridge
import "example.org/check/leaf"
func Expose(h *leaf.Header)int{return leaf.Inspect(h)}
func Echo[T interface{*leaf.Header}](h T)T{return h}
func Count[T ~int](x *T)T{return *x}
`
	const main = `package main
import "example.org/check/bridge"
func main(){n:=42;println(bridge.Count(&n))}
`
	write(t, dir, "leaf/leaf.go", leaf)
	write(t, dir, "bridge/bridge.go", bridge)
	write(t, dir, "main.go", main)
	checkProfiles(t, dir, "42\n")

	// A retained method set needs all its signatures. A retained free
	// function can also reference the dependency through a local helper.
	for _, decl := range []string{
		"type T int;func(T) Hidden()*leaf.Header{return nil}",
		"var fn=Expose",
		"func init(){println(Expose(nil))}",
	} {
		write(t, dir, "bridge/bridge.go", bridge+decl)
		rejectSelectedImport(t, dir)
	}
	write(t, dir, "bridge/bridge.go", bridge)
	write(t, dir, "leaf/leaf.go", leaf+"func init(){println(7)}")
	rejectSelectedImport(t, dir)
	write(t, dir, "leaf/leaf.go", leaf)

	// The importing package needs Expose's signature even though the
	// function making the call will not run.
	const api = `package api
import "example.org/check/bridge"
func Count(p *int)int{return bridge.Count(p)}
`
	write(t, dir, "main.go", strings.ReplaceAll(main, "bridge", "api"))
	write(t, dir, "api/api.go", api+"func Unused()int{return bridge.Expose(nil)}")
	rejectSelectedImport(t, dir)
	write(t, dir, "api/api.go", api)
	checkProfiles(t, dir, "42\n")

	// Omission must not hide a type error in the unused declaration.
	write(t, dir, "bridge/bridge.go", bridge+"func Bad(x leaf.Missing){}")
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "undefined: leaf.Missing") {
		t.Fatalf("missing source type check: %v %s", err, out)
	}
}

// Keep the same import paths and build cache while changing which
// declarations can reach the unchecked package.
func TestOwnershipDeclarationGraph(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "unsafe"
type Header struct{ Data unsafe.Pointer }
func Load() int { return int(unsafe.Sizeof(Header{})) }
`)
	write(t, dir, "values/values.go", `package values
func Load[T ~int](p *T) T { return *p }
`)
	const bridge = `package bridge
import (
 "example.org/check/leaf"
 storage "example.org/check/values"
)
type Disk int
func (Disk) Load() int { return leaf.Load() }
//go:noinline
func Read(p *int) int { return storage.Load(p) }
`
	const main = `package main
import "example.org/check/bridge"
func main(){ n:=42; println(bridge.Read(&n)) }
`
	write(t, dir, "main.go", main)
	write(t, dir, "bridge/bridge.go", bridge)
	checkProfiles(t, dir, "42\n")
	for _, extra := range []string{
		"func init(){ storage:=Disk(0); println(storage.Load()) }",
		"//go:noinline\n\nfunc readDisk() int { return leaf.Load() }",
		"func init(){ var r interface{Load() int} = Disk(0); println(r.Load()) }",
		"var use = Disk.Load",
	} {
		write(t, dir, "bridge/bridge.go", bridge+extra)
		rejectSelectedImport(t, dir)
	}
	write(t, dir, "bridge/bridge.go", bridge)
	write(t, dir, "main.go", strings.Replace(main, "bridge.Read(&n)", "bridge.Disk(n).Load()", 1))
	rejectSelectedImport(t, dir)
	write(t, dir, "main.go", main)
	checkProfiles(t, dir, "42\n")
}

// A concrete method refers to one implementation. Substituting an
// interface or a type parameter can make a second implementation live.
func TestOwnershipConcreteDispatch(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "example.org/check/reader"
func main(){ println(reader.Run()) }`)
	const source = `package reader
import "unsafe"
type Word int
type Raw int
func (w Word) Load() int { return int(w) }
func (r Raw) Load() int { return int(unsafe.Sizeof(r)) }
`
	write(t, dir, "reader/reader.go", source+"func Run() int { return Word(42).Load() }")
	checkProfiles(t, dir, "42\n")
	for _, body := range []string{
		"func Run() int { return Raw(42).Load() }",
		"func Run() int { var w interface{Load() int} = Raw(42); return w.Load() }",
		"func call[T interface{Load() int}](v T) int {return v.Load()}; func Run() int {return call(Raw(42))}",
	} {
		write(t, dir, "reader/reader.go", source+body)
		rejectSelectedImport(t, dir)
	}
}

// Reuse the same import graph across changes to the caller and initializer.
// Only the unused implementation refers to the unchecked package.
func TestPrivateInterfaceDependency(t *testing.T) {
	dir := setup(t)
	const leaf = `package leaf
import "unsafe"
type Address = unsafe.Pointer
type Header struct{ Data Address }
const key = 2
var names = []string{key: "name"}
func Read() int { return len(names) }
`
	const app = `package main
import "example.org/check/bridge"
func main(){ println(bridge.Answer()) }`
	write(t, dir, "leaf/leaf.go", leaf)
	write(t, dir, "bridge/bridge.go", `package bridge
import "example.org/check/leaf"
type reader interface{ Read() int }
type Counter int
func (Counter) Read() int { return leaf.Read() }
func Answer() int { return 42 }
`)
	write(t, dir, "main.go", app)
	checkProfiles(t, dir, "42\n")
	write(t, dir, "main.go", strings.Replace(app, "bridge.Answer()", "bridge.Counter(0).Read()", 1))
	rejectSelectedImport(t, dir)
	write(t, dir, "main.go", app)
	write(t, dir, "leaf/leaf.go", leaf+"func init(){println(7)}")
	rejectSelectedImport(t, dir)
	write(t, dir, "leaf/leaf.go", leaf)
	checkProfiles(t, dir, "42\n")
}

// A request for metadata cannot stand in for a compiler proof. A task
// with even one executable initializer must survive every importer.
func TestTypeOnlyRuntimeInit(t *testing.T) {
	dir := setup(t)
	tool := testenv.GoToolPath(t)
	run, must := archiveCommands(t, dir)
	rt := strings.TrimSpace(must(tool, "list", "-export", "-f", "{{.Export}}", "runtime"))
	write(t, dir, "use.cfg", "packagefile bridge=bridge.a\nownershiproots Read\nownershiptypeonly bridge\n")
	write(t, dir, "use.go", `package use
import "bridge"
func Read() int {return 42}
func Other() int {return bridge.Value()}
`)
	for _, tc := range []struct {
		name                               string
		std, request, leafInit, bridgeInit bool
		want                               string
	}{
		{"runtime only", true, true, false, false, ""},
		{"no request", true, false, false, false, "requires initialization"},
		{"outside standard library", false, true, false, false, "requires initialization"},
		{"transitive init", true, true, true, false, "requires initialization"},
		{"direct init", true, true, false, true, "requires initialization"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			leaf := `package leaf
import _ "runtime"
func Value() int {return 7}
`
			bridge := `package bridge
import "leaf"
func Value() int {return leaf.Value()}
`
			if tc.leafInit {
				leaf += "func init(){println(1)}"
			}
			if tc.bridgeInit {
				bridge += "func init(){println(2)}"
			}
			cfg := "packagefile runtime=" + rt + "\n"
			if tc.request {
				cfg += "ownershipmetadata\n"
			}
			write(t, dir, "leaf.cfg", cfg)
			write(t, dir, "leaf.go", leaf)
			args := []string{"tool", "compile", "-p", "leaf", "-pack", "-importcfg", "leaf.cfg", "-o", "leaf.a"}
			if tc.std {
				args = append(args, "-std")
			}
			must(tool, append(args, "leaf.go")...)
			write(t, dir, "bridge.cfg", "packagefile leaf=leaf.a\nownershipmetadata\n")
			write(t, dir, "bridge.go", bridge)
			must(tool, "tool", "compile", "-p", "bridge", "-pack", "-importcfg", "bridge.cfg", "-o", "bridge.a", "bridge.go")
			out, err := run(tool, "tool", "compile", "-p", "use", "-complete", "-ownership", "-importcfg", "use.cfg", "-o", "use.a", "use.go")
			if (err == nil) != (tc.want == "") || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want %q, got %v %s", tc.want, err, out)
			}
		})
	}
}

// The full sort package includes reflection-dependent operations. Check
// both directions of the cache transition between passive and live use.
func TestSortDependencies(t *testing.T) {
	dir := setup(t)
	const main = `package main
import "sort"
func main(){
	x := make([]int, 3)
	x[0] = 15
	x[1] = 2
	x[2] = 6
	sort.Ints(x)
	println(x[0], x[1], x[2])
}`
	write(t, dir, "main.go", main)
	checkProfiles(t, dir, "2 6 15\n")
	write(t, dir, "main.go", strings.Replace(main, "sort.Ints(x)", "sort.Slice(x, func(i,j int)bool{return x[i]<x[j]})", 1))
	rejectSelectedImport(t, dir)
	write(t, dir, "main.go", main)
	checkProfiles(t, dir, "2 6 15\n")
}
