// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package load

import (
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"testing"
)

func TestOwnershipRoots(t *testing.T) {
	dir := t.TempDir()
	data := map[string]string{
		"a.go": `package main
import x "lib"
import _ "boot"
func main(){x.Z();x.A()}`,
		"b.go": `package main
import x "other"
import "lib"
func b(){x.Z();alt.B()}`,
		"c.go": `package main
func h(obj interface{Read()}){obj.Read()}`,
	}
	for name, src := range data {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0666); err != nil {
			t.Fatal(err)
		}
	}
	var app, lib, other, boot Package
	app.Dir, app.Name, app.GoFiles = dir, "main", []string{"b.go", "a.go", "c.go"}
	lib.Name, other.Name, boot.Name = "alt", "other", "boot"
	app.Internal.RawImports = []string{"boot", "lib", "other"}
	app.Internal.Imports = []*Package{&boot, &lib, &other}
	checked := map[*Package]bool{&app: true, &lib: true, &other: true, &boot: true}

	// A library requested alongside its client keeps its full archive.
	ownershipRoots([]*Package{&app, &other}, checked)
	if other.Internal.OwnershipRoots != "" {
		t.Fatal("partial archive for an explicit library")
	}
	lib.Internal.OwnershipRoots = ""
	// Incomplete source sets need complete archives.
	app.GoFiles = append(app.GoFiles, "missing.go")
	ownershipRoots([]*Package{&app}, checked)
	if lib.Internal.OwnershipRoots != "" {
		t.Fatal("partial archive despite unreadable source")
	}
	app.GoFiles = app.GoFiles[:3]
	ownershipRoots([]*Package{&app}, checked)
	for p, want := range map[*Package]string{
		&app:   "",
		&lib:   "ownershiproots .Read A B Z\n",
		&other: "ownershiproots .Read Z\n",
		&boot:  "ownershiproots .Read\n",
	} {
		if got := p.Internal.OwnershipRoots; got != want {
			t.Errorf("%s roots = %q, want %q", p.Name, got, want)
		}
	}
}

func TestOwnershipSharedRoots(t *testing.T) {
	dir := t.TempDir()
	for name, src := range map[string]string{
		"app.go": `package main; import "bits"; func main(){bits.Read()}`,
		"rt.go":  `package runtime; import b "bits"; func f(){b.Write()}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0666); err != nil {
			t.Fatal(err)
		}
	}
	var app, rt, lib Package
	app.Dir, app.Name, app.GoFiles = dir, "main", []string{"app.go"}
	rt.Dir, rt.Name, rt.GoFiles = dir, "runtime", []string{"rt.go"}
	lib.Name = "bits"
	app.Internal.RawImports = []string{"bits"}
	app.Internal.Imports = []*Package{&lib, &rt}
	rt.Internal.RawImports = []string{"bits"}
	rt.Internal.Imports = []*Package{&lib}
	ownershipRoots([]*Package{&app}, map[*Package]bool{&app: true, &lib: true})
	if got, want := lib.Internal.OwnershipRoots, "ownershiproots Read Write\n"; got != want || rt.Internal.OwnershipRoots != "" {
		t.Fatalf("shared roots = %q, want %q, runtime roots = %q", got, want, rt.Internal.OwnershipRoots)
	}
}

func TestOwnershipImportShadow(t *testing.T) {
	for _, tc := range []struct {
		name, src, want string
	}{
		{"package", "func f(){x.Hash(nil)}", "Hash"},
		{"parameter", "func f(x T){x.Hash(nil)}", ".Hash Hash"},
		{"short", "func f(){x:=get();x.Hash(nil)}", ".Hash Hash"},
		{"range", "func f(){for _,x:=range xs{x.Hash(nil)}}", ".Hash Hash"},
		{"generic", "func f[x T](){x.Hash(nil)}", ".Hash Hash"},
		{"nested", "func f(){x.New().Hash(nil)}", ".Hash New"},
		{"other", "func f(){x.Hash(nil);y.Hash(nil)}", ".Hash Hash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			src := "package main; import x \"lib\"; " + tc.src
			if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(src), 0666); err != nil {
				t.Fatal(err)
			}
			var app, lib Package
			app.Dir, app.Name, app.GoFiles = dir, "main", []string{"main.go"}
			lib.Name = "lib"
			app.Internal.RawImports = []string{"lib"}
			app.Internal.Imports = []*Package{&lib}
			ownershipRoots([]*Package{&app}, map[*Package]bool{&app: true, &lib: true})
			if got, want := lib.Internal.OwnershipRoots, "ownershiproots "+tc.want+"\n"; got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}
}

// The receiver package has no direct selector in main. A forwarding
// cycle must terminate without pulling in an unused method.
func TestOwnershipTemplateRoots(t *testing.T) {
	for _, tc := range []struct{ name, imports, body string }{
		{"alias", `import h "helper"`, `h.Outer(r)`},
		{"dot", `import . "helper"`, `Outer(r)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			pkg := func(name, src string) *Package {
				t.Helper()
				file := name + ".go"
				if err := os.WriteFile(filepath.Join(dir, file), []byte("package "+name+"\n"+src), 0666); err != nil {
					t.Fatal(err)
				}
				p := new(Package)
				p.Name, p.Dir, p.GoFiles = name, dir, []string{file}
				return p
			}
			app := pkg("main", `import("bridge";"reader")
func main(){bridge.Fill(reader.Source(0))}`)
			bridge := pkg("bridge", tc.imports+`
func Fill(r R){`+tc.body+`}`)
			helper := pkg("helper", `
func Outer(r R){private(r)}
func private(r R){Inner(r);r.FromPrivate()}
func Inner(x R){if s,ok:=x.(Fast);ok{return s.ReadString()};if r,ok:=x.(Next);ok{return r.Step()};Outer(x);x.Read()}
func Unused(r R){r.Omit()}`)
			reader := pkg("reader", `type Source int
type Other int
func (Source) FromPrivate(){}
func (Source) SourceStep(){}
func (Source) Read(){}
func (Source) ReadString(){}
func (Source) Dead(){}
func (Source) Omit(){}
func (Source) Step(r R){r.SourceStep()}
func (Other) Step(r R){r.OtherStep()}
func (Other) OtherStep(r R){r.Step()}
func (Source) Unused(r R){r.Dead()}`)
			app.Internal.RawImports = []string{"bridge", "reader"}
			app.Internal.Imports = []*Package{bridge, reader}
			bridge.Internal.RawImports = []string{"helper"}
			bridge.Internal.Imports = []*Package{helper}
			ownershipRoots([]*Package{app}, map[*Package]bool{app: true, bridge: true, helper: true, reader: true})
			if got, want := reader.Internal.OwnershipRoots, "ownershiproots .FromPrivate .OtherStep .Read .ReadString .SourceStep .Step Source\n"; got != want {
				t.Fatalf("reader roots = %q, want %q", got, want)
			}
		})
	}
}

func TestOwnershipLibraryRoots(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "lib.go"), []byte(`package lib; import "dep"; func Use(){dep.A()}; func unused(){dep.B()}`), 0666); err != nil {
		t.Fatal(err)
	}
	for _, explicit := range []bool{false, true} {
		var lib, dep Package
		lib.Dir, lib.Name, lib.GoFiles = dir, "lib", []string{"lib.go"}
		dep.Name = "dep"
		lib.Internal.RawImports = []string{"dep"}
		lib.Internal.Imports = []*Package{&dep}
		pkgs := []*Package{&lib}
		want := "ownershiproots A B\n"
		if explicit {
			pkgs = append(pkgs, &dep)
			want = ""
		}
		ownershipRoots(pkgs, map[*Package]bool{&dep: true, &lib: true})
		if got := dep.Internal.OwnershipRoots; got != want || lib.Internal.OwnershipRoots != "" {
			t.Errorf("explicit %t: lib %q, dep %q, want full library and dep %q", explicit, lib.Internal.OwnershipRoots, got, want)
		}
	}
}

func ownershipTestFile(t *testing.T) func(string, string, ...*Package) *Package {
	t.Helper()
	dir := t.TempDir()
	return func(name, source string, imports ...*Package) *Package {
		t.Helper()
		file := name + ".go"
		if err := os.WriteFile(filepath.Join(dir, file), []byte("package "+name+"\n"+source), 0666); err != nil {
			t.Fatal(err)
		}
		p := new(Package)
		p.Dir, p.Name, p.GoFiles = dir, name, []string{file}
		for _, dep := range imports {
			p.Internal.RawImports = append(p.Internal.RawImports, dep.Name)
		}
		p.Internal.Imports = imports
		return p
	}
}

func TestOwnershipTypeTestRoots(t *testing.T) {
	pkg := ownershipTestFile(t)
	source := pkg("source", `type Number int
func(Number) Read(){}
func(Number) Count(){}
func(Number) Write(){}
func(Number) Unrelated(){}
func(Number) Omit(){}`)
	leaf := pkg("leaf", `
func Read(x any) {
 if v,ok:=x.(Reader);ok { v.Read() }
 switch v:=(x).(type){
 case Counter:
  if b { (v).Count() }
 case Stream:
  v.Write()
 }
 v:=other()
 v.Unrelated()
 switch w:=other().(type){case Counter:w.Omit()}
}`)
	bridge := pkg("bridge", `import "leaf"
func Call(x any){leaf.Read(x)}`, leaf)
	app := pkg("main", `import("bridge";"source")
func main(){bridge.Call(source.Number(1))}`, bridge, source)
	ownershipRoots([]*Package{app}, map[*Package]bool{app: true, source: true, bridge: true, leaf: true})
	if got, want := source.Internal.OwnershipRoots, "ownershiproots .Count .Read .Write Number\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestOwnershipSiblingTemplates(t *testing.T) {
	file := ownershipTestFile(t)
	common := file("common", `func Read(r R){r.Read(nil)}
func Write(w W){w.Write(nil)}`)
	source := file("source", "type R int;var In R;func(R) Read(){};func(R) Write(){}")
	sink := file("sink", "type W int;var Out W;func(W) Read(){};func(W) Write(){}")
	left := file("left", `import("source";"common")
func Run(){common.Read(source.In)}`, source, common)
	right := file("right", `import("sink";"common")
func Run(){common.Write(sink.Out)}`, sink, common)
	app := file("main", `import("left";"right")
func main(){left.Run();right.Run()}`, left, right)
	checked := map[*Package]bool{common: true, source: true, sink: true, left: true, right: true, app: true}
	ownershipRoots([]*Package{app}, checked)
	for p, want := range map[*Package]string{
		common: "ownershiproots Read Write\n",
		source: "ownershiproots .Read In\n",
		sink:   "ownershiproots .Write Out\n",
	} {
		if got := p.Internal.OwnershipRoots; got != want {
			t.Errorf("%s roots = %q, want %q", p.Name, got, want)
		}
	}
}

func TestOwnershipIndirectReceiver(t *testing.T) {
	file := ownershipTestFile(t)
	sink := file("sink", `type private struct{}
var Writer W = private{}
func(private) Write(){}
func(private) WriteString(){}
func(private) Other(){}`)
	helper := file("helper", `func Send(w W) {
 if sw,ok:=w.(StringWriter);ok {sw.WriteString("text");return}
 w.Write(nil)
}
func Unused(w W){w.Other()}`)
	bridge := file("bridge", `import("sink";"helper")
func Relay(w W) {helper.Send(sink.Writer);helper.Send(w)}`, sink, helper)
	app := file("main", `import "bridge"
func main(){bridge.Relay(writer{})}`, bridge)
	ownershipRoots([]*Package{app}, map[*Package]bool{app: true, bridge: true, helper: true, sink: true})
	if got, want := sink.Internal.OwnershipRoots, "ownershiproots .Write .WriteString Writer\n"; got != want {
		t.Fatalf("sink roots = %q, want %q", got, want)
	}
}

// Run and Step are selected only by helpers in other packages. Keeping
// Run makes Route live, which in turn selects Step. Its helper adds
// another package-level root that was absent on the original walk.
func TestOwnershipLateMethodRoots(t *testing.T) {
	dir := t.TempDir()
	checked := make(map[*Package]bool)
	file := func(name, src string, deps ...*Package) *Package {
		p := new(Package)
		p.Dir, p.Name, p.GoFiles = dir, name, []string{name + ".go"}
		if err := os.WriteFile(filepath.Join(dir, p.GoFiles[0]), []byte("package "+name+"\n"+src), 0666); err != nil {
			t.Fatal(err)
		}
		for _, dep := range deps {
			p.Internal.RawImports = append(p.Internal.RawImports, dep.Name)
			p.Internal.Imports = append(p.Internal.Imports, dep)
		}
		checked[p] = true
		return p
	}
	leaf := file("leaf", `func Value()int{return 1}
func Unused()int{return 2}`)
	mid := file("mid", `import "leaf"
func Transfer()int{return leaf.Value()}
func Dead()int{return leaf.Unused()}`, leaf)
	b := file("b", `import "mid"
type B int
func(B) Step()int{return mid.Transfer()}
func(B) Dead()int{return mid.Dead()}`, mid)
	box := file("box", `type I interface{Step()int}
func Route(v I)int{return v.Step()}`)
	a := file("a", `import("b";"box")
type A int
func(A) Run()int{return box.Route(b.B(0))}`, box, b)
	outer := file("outer", `type I interface{Run()int}
func Call(v I)int{return v.Run()}`)
	for _, deps := range [][]*Package{{a, outer}, {outer, a}} {
		app := file("main", `import("a";"outer")
func main(){println(outer.Call(a.A(0)))}`, deps...)
		for p := range checked {
			p.Internal.OwnershipRoots = ""
		}
		ownershipRoots([]*Package{app}, checked)
		for p, want := range map[*Package]string{a: ".Run A", b: ".Step B", mid: "Transfer", leaf: "Value"} {
			if got := p.Internal.OwnershipRoots; got != "ownershiproots "+want+"\n" {
				t.Errorf("%s roots = %q, want %s", p.Name, got, want)
			}
		}
	}
}

// Only the final type declaration can supply the method. The intervening
// packages expose its aliases in return types without ever calling it.
// A retained body can itself require a previously omitted dependency.
func TestOwnershipReturnedMethods(t *testing.T) {
	file := ownershipTestFile(t)
	dep := file("dep", `func Live()int{return 1}
func Dead()int{return 0}`)
	leaf := file("leaf", `import "dep"
type N int
func(n N)Next() N{return n}
func(n *N)Value()int{return dep.Live()}
func(n N)Dead()int{return dep.Dead()}
func Value()int{return dep.Dead()}`, dep)
	mid := file("mid", `import l "leaf"
type Alias=l.N`, leaf)
	bridge := file("bridge", `import "mid"
type Local=mid.Alias
func Get() *Local{return nil}`, mid)
	app := file("main", `import "bridge"
func main(){x:=bridge.Get().Next();println(x.Value())}`, bridge)
	ownershipRoots([]*Package{app}, map[*Package]bool{app: true, bridge: true, mid: true, leaf: true, dep: true})
	for p, want := range map[*Package]string{leaf: ".Next .Value N", mid: "Alias", bridge: "Get", dep: "Live"} {
		if got := p.Internal.OwnershipRoots; got != "ownershiproots "+want+"\n" {
			t.Errorf("%s roots = %q, want %q", p.Name, got, want)
		}
	}
}

func TestOwnershipResultSiblings(t *testing.T) {
	file := ownershipTestFile(t)
	a := file("a", `type T int
func (T) Read(){}
func (T) Write(){}`)
	b := file("b", `type T int
func (T) Read(){}
func (T) Write(){}`)
	bridge := file("bridge", `import("a";"b")
func A()a.T{return 0}
func B()b.T{return 1}`, a, b)
	left := file("left", `import "bridge"
func F(){bridge.A().Read()}`, bridge)
	right := file("right", `import "bridge"
func G(){bridge.B().Write()}`, bridge)
	app := file("main", `import("left";"right")
func main(){left.F();right.G()}`, left, right)
	ownershipRoots([]*Package{app}, map[*Package]bool{app: true, left: true, right: true, bridge: true, a: true, b: true})
	for p, want := range map[*Package]string{a: ".Read T", b: ".Write T"} {
		if got := p.Internal.OwnershipRoots; got != "ownershiproots "+want+"\n" {
			t.Errorf("%s roots = %q, want %q", p.Name, got, want)
		}
	}
}

func TestOwnershipReturnedTemplate(t *testing.T) {
	file := ownershipTestFile(t)
	input := file("input", `type Source int
func(Source)Read()int{return 42}
func(Source)Skip()int{return 0}`)
	leaf := file("leaf", `type Reader interface{ Read()int }
type Consumer int
func(Consumer)Use(r Reader)int{return r.Read()}
func(Consumer)Skip()int{return 0}`)
	bridge := file("bridge", `import "leaf"
func Target()leaf.Consumer{return 0}`, leaf)
	origin := file("origin", `import "input"
func Get()input.Source{return 0}`, input)
	app := file("main", `import("bridge";"origin")
func main(){println(bridge.Target().Use(origin.Get()))}`, bridge, origin)
	ownershipRoots([]*Package{app}, map[*Package]bool{app: true, leaf: true, bridge: true, origin: true, input: true})
	for p, want := range map[*Package]string{input: ".Read Source", leaf: ".Use Consumer"} {
		if got := p.Internal.OwnershipRoots; got != "ownershiproots "+want+"\n" {
			t.Errorf("%s roots = %q, want %q", p.Name, got, want)
		}
	}
}

// A dependency imported by one file supplies a receiver used by a
// different file. Preserve both direct calls and indirect selections.
func TestOwnershipImplicitMethods(t *testing.T) {
	dir := t.TempDir()
	app := &Package{}
	app.Dir, app.Name, app.GoFiles = dir, "main", []string{"main.go"}
	rt := &Package{}
	rt.Dir, rt.Name, rt.GoFiles = dir, "rt", []string{"bridge.go", "calls.go"}
	lib := &Package{}
	lib.Name = "lib"
	app.Internal.RawImports = []string{"lib"}
	app.Internal.Imports = []*Package{lib, rt}
	rt.Internal.RawImports = []string{"lib"}
	rt.Internal.Imports = []*Package{lib}
	for name, src := range map[string]string{
		"main.go":   `package main; import "lib"; func main(){lib.Start()}`,
		"bridge.go": `package rt; import l "lib"; var obj=l.New()`,
		"calls.go":  `package rt; func g(){obj./*gap*/Read().Close();_ = obj.Write;_ = ".Ignored"}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0666); err != nil {
			t.Fatal(err)
		}
	}
	ownershipRoots([]*Package{app}, map[*Package]bool{app: true, lib: true})
	if got, want := lib.Internal.OwnershipRoots, "ownershiproots .Close .Read .Write New Start\n"; got != want {
		t.Fatalf("roots = %q, want %q", got, want)
	}
	for _, src := range []string{
		`package rt; import "lib"; func f(){lib.New()}`,
		`package rt; import x "lib"; func f(x T){x.Read()}`,
		`package rt; import . "lib"; func f(){New()}`,
		"package rt; import \"l\\x69b\"; var x=lib.X",
		"package rt; var x=\x00",
	} {
		if ownershipMethodUses("file.go", []byte(src), map[string]*Package{"lib": lib}, make(map[string]bool)) {
			t.Errorf("expected full parse of %q", src)
		}
	}
}

// Compare the token scan with the full syntax walk. A checked import
// requires the full walk even when its only mention is a type.
func FuzzOwnershipMethodUses(f *testing.F) {
	for _, src := range []string{
		`package p; func f(){x./**/Read().Close();_=(*T).Write}`,
		`package p; import "other"; type T = other.Collection[other.Pair]; var f=T.Map`,
		`package p; func f(){_=x.(T).Δ;_=x.y;_=".String";g(v...)}`,
		"package p; func f(){_=x.//comment\nName; _=0.03e2}",
		`package p; import . "other"; func f(){_=a[3].X}`,
	} {
		f.Add(src)
	}
	f.Fuzz(func(t *testing.T, src string) {
		fset := token.NewFileSet()
		tree, err := parser.ParseFile(fset, "file.go", src, parser.SkipObjectResolution)
		if err != nil {
			return
		}
		got, want := make(map[string]bool), make(map[string]bool)
		if !ownershipMethodUses("file.go", []byte(src), nil, got) {
			t.Fatal("valid source required a full parse")
		}
		ownershipUses(&Package{}, tree, nil, nil, want, nil)
		if !maps.Equal(got, want) {
			t.Fatalf("scanned %v, parsed %v", got, want)
		}
	})
}

func TestOwnershipStoredMethodRoots(t *testing.T) {
	file := ownershipTestFile(t)
	reader := file("reader", `type Source int
func(Source) Read(){}
func(Source) Write(){}
func(Source) Flush(){}`)
	stream := file("stream", `
type Pair struct { Input Reader; Output Writer }
func (s *Pair) pump(){s.Input.Read(nil)}
func (s *Pair) Fill(){s.pump()}
func (s *Pair) Unused(){s.Output.Write(nil)}
func Drain(s *Pair){s.Output.Flush()}
`)
	app := file("main", `import("reader";"stream")
func main(){
 b:=stream.Pair{Input:reader.Source(0)}
 b.Fill()
 stream.Drain(&b)
}`, reader, stream)
	ownershipRoots([]*Package{app}, map[*Package]bool{app: true, reader: true, stream: true})
	if got, want := reader.Internal.OwnershipRoots, "ownershiproots .Flush .Read Source\n"; got != want {
		t.Fatalf("reader roots = %q, want %q", got, want)
	}
}

// A template dispatches on its caller's values, including an optional
// method selected through a type test in a private helper.
func TestOwnershipArgumentRoots(t *testing.T) {
	for _, tc := range []struct {
		name, more string
		broad      bool
	}{
		{"closed", "", false},
		{"union", "helper.Send(right.Input)", true},
		{"unknown", "x:=right.Input; helper.Send(x)", true},
		{"function value", "f:=helper.Send; f(right.Input)", true},
		{"shadow", "left:=right.Input;helper.Send(left.Input)", true},
		{"other helper", "helper.Other(right.Input)", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := ownershipTestFile(t)
			const stream = `type S int
var Input S
func(S) Read(){}
func(S) WriteTo(){}
func(S) Unused(){}`
			left := file("left", stream)
			right := file("right", stream)
			helper := file("helper", `func Send(r R){inner(r)}
func Other(r R){inner(r)}
func inner(r R){if w,ok:=r.(WriterTo);ok{w.WriteTo();return};r.Read()}`)
			app := file("main", `import("helper";"left";"right")
func main(){_=right.Input; helper.Send(left.Input)}
func extra(){`+tc.more+`}`, helper, left, right)
			ownershipRoots([]*Package{app}, map[*Package]bool{app: true, helper: true, left: true, right: true})
			const all = "ownershiproots .Read .WriteTo Input\n"
			if got := left.Internal.OwnershipRoots; got != all {
				t.Fatalf("left = %q, want %q", got, all)
			}
			want := "ownershiproots Input\n"
			if tc.broad {
				want = all
			}
			if got := right.Internal.OwnershipRoots; got != want {
				t.Fatalf("right = %q, want %q", got, want)
			}
		})
	}
}
