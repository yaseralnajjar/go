// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package load

import (
	"go/ast"
	"os"
	"path/filepath"
	"testing"
)

func TestOwnershipBodyRoots(t *testing.T) {
	for _, tc := range []struct {
		name, extra string
		keep        bool
	}{
		{"unused cycle", "", false},
		{"private method", "type S int;func(S) read()int{return hidden()}", false},
		{"private pointer method", "type S int;func(*S) read()int{return hidden()}", false},
		{"recursive methods", "type S int;func(s S) read()int{return s.loop()};func(s S) loop()int{return s.read()+hidden()}", false},
		{"method expression", "type S int;func(S) read()int{return hidden()};var f=S.read", true},
		{"method value", "type S int;func(*S) read()int{return hidden()};var s S;var f=s.read", true},
		{"interface", "type S int;func(S) read()int{return hidden()};type I interface{read()int}", true},
		{"unused private interface", "type S int;func(S) read()int{return hidden()};type reader interface{read()int}", false},
		{"used private interface", "type S int;func(S) read()int{return hidden()};type reader interface{read()int};var x reader=S(0)", true},
		{"private alias", "type S int;func(S) read()int{return hidden()};type reader interface{read()int};type Reader=reader", true},
		{"embedded interface", "type S int;func(S) read()int{return hidden()};type reader interface{read()int};type Reader interface{reader}", true},
		{"private interface call", "type S int;func(S) read()int{return hidden()};type reader interface{read()int};var f=reader.read", true},
		{"unused private dispatch", "type S int;func(S) read()int{return hidden()};type reader interface{read()int};func unused(r reader){r.read()}", false},
		{"unused forwarded call", "type S int;func(S) read()int{return hidden()};func(s S) Forward()int{return s.read()}", false},
		{"forwarded call", "type S int;func(S) read()int{return hidden()};func(s S) Forward()int{return s.read()}", true},
		{"another receiver", "type S int;type T int;func(S) read()int{return hidden()};func(T) read()int{return 0};var f=T.read", true},
		{"generic receiver", "type S[T any] int;func(S[T]) read()int{return hidden()}", true},
		{"generic pointer", "type S[T any] int;func(*S[T]) read()int{return hidden()}", true},
		{"independent linkname", "//go:linkname helper other.helper", false},
		{"other linknamestd", "//go:linknamestd hidden other.hidden", true},
		{"ambiguous directive", "//go:linkname", true},
		{"startup", "func init(){hidden()}", true},
		{"initializer", "var data=hidden()", true},
		{"callback", "var callback=hidden", true},
		{"literal", "var callback=func()int{return hidden()}", true},
		{"unused exported method", "type S int;func(S) M()int{return hidden()}", false},
		{"selected method", "type S int;func(S) M()int{return hidden()}", true},
		{"error method", "type S int;func(S) Error()string{hidden();return \"error\"}", true},
		{"unused generic", "func F[T any](x T)int{return hidden()}", false},
		{"generic instance", "func F[T any](x T)int{return hidden()}", true},
		{"generic value", "func F[T any](x T)int{return hidden()};var callback=F[int]", true},
		{"indirect", "func Indirect()func()int{return hidden}", true},
		{"other file directive", "//go:linkname hidden other.hidden", true},
		{"compiler directive", "//go:noinline\nfunc other()int{return hidden()}", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			use := "bridge.Live()"
			if tc.name == "forwarded call" {
				use += ";bridge.S(0).Forward()"
			}
			if tc.name == "selected method" {
				use += ";bridge.S(0).M()"
			}
			if tc.name == "generic instance" {
				use += ";bridge.F(1)"
			}
			if tc.name == "indirect" {
				use += ";_=bridge.Indirect"
			}
			files := map[string]string{
				"main.go": `package main
import "bridge"
func main(){` + use + `}`,
				"bridge.go": `package bridge
import x "leaf"
func Live()int{return helper()}
func hidden()int{if x.Unused()>0{return peer()};return 0}
func peer()int{return hidden()}
`,
				"other.go": `package bridge
import y "leaf"
func helper()int{return y.Answer()}
` + tc.extra,
			}
			for name, s := range files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0666); err != nil {
					t.Fatal(err)
				}
			}
			var app, bridge, leaf Package
			app.Dir, app.Name, app.GoFiles = dir, "main", []string{"main.go"}
			bridge.Dir, bridge.Name, bridge.GoFiles = dir, "bridge", []string{"bridge.go", "other.go"}
			leaf.Name = "leaf"
			app.Internal.RawImports = []string{"bridge"}
			app.Internal.Imports = []*Package{&bridge}
			bridge.Internal.RawImports = []string{"leaf"}
			bridge.Internal.Imports = []*Package{&leaf}
			ownershipRoots([]*Package{&app}, map[*Package]bool{&app: true, &bridge: true, &leaf: true})
			want := "ownershiproots Answer"
			if tc.keep {
				want += " Unused"
			}
			if got := leaf.Internal.OwnershipRoots; got != want+"\n" {
				t.Fatalf("leaf roots %q, want %q", got, want)
			}
		})
	}
}

// Compute the reachable set independently by transitive closure. The
// generator includes recursive components with no incoming live edge.
func FuzzOwnershipBodies(f *testing.F) {
	f.Add([]byte{1, 2, 3, 0, 5, 4}, byte(1))
	f.Add([]byte{2, 0, 1}, byte(0))
	f.Add([]byte{0xc1, 0x82, 0x42, 0x84}, byte(0))
	f.Add([]byte{0x61, 0x22, 3, 1}, byte(0))
	f.Add([]byte{0, 0, 0, 0, 0, 0, 0, 1}, byte(128))
	f.Fuzz(func(t *testing.T, edges []byte, roots byte) {
		const n = 8
		if len(edges) > n*n {
			return
		}
		// A signature may itself refer to another function (for
		// instance, through the length of an array parameter).
		var signatures byte
		var reach [n]byte
		var bodies [n]*ast.BlockStmt
		file := new(ast.File)
		selected := make(map[string]bool)
		name := func(i int) string { return string(rune('A' + i)) }
		for i := range n {
			reach[i] = 1 << i
			if roots>>i&1 != 0 {
				selected[name(i)] = true
			}
			bodies[i] = new(ast.BlockStmt)
			typ := &ast.FuncType{Params: new(ast.FieldList)}
			if i < len(edges) {
				if edges[i]&0x80 != 0 {
					typ.TypeParams = &ast.FieldList{List: []*ast.Field{{Names: []*ast.Ident{ast.NewIdent("T")}, Type: ast.NewIdent("any")}}}
				}
				if edges[i]&0x40 != 0 {
					signatures |= 1 << i
					selected["@"+name(i)] = true
					if typ.TypeParams != nil {
						roots |= 1 << i
					}
				}
			}
			file.Decls = append(file.Decls, &ast.FuncDecl{Name: ast.NewIdent(name(i)), Type: typ, Body: bodies[i]})
		}
		for j, b := range edges {
			x, y := j%n, int(b%n)
			reach[x] |= 1 << y
			call := &ast.CallExpr{Fun: ast.NewIdent(name(y))}
			if b&0x20 != 0 {
				sig := file.Decls[x].(*ast.FuncDecl).Type
				sig.Params.List = append(sig.Params.List, &ast.Field{Type: &ast.ArrayType{Len: call, Elt: ast.NewIdent("int")}})
				if signatures>>x&1 != 0 {
					roots |= 1 << y
				}
			} else {
				bodies[x].List = append(bodies[x].List, &ast.ExprStmt{X: call})
			}
		}
		for k := range reach {
			for i := range reach {
				if reach[i]>>k&1 != 0 {
					reach[i] |= reach[k]
				}
			}
		}
		var live byte
		for i := range reach {
			if roots>>i&1 != 0 {
				live |= reach[i]
			}
		}
		var syntax ownershipSyntax
		unused := syntax.unusedBodies([]ownershipFile{{File: file}}, selected)
		for i, body := range bodies {
			sig := file.Decls[i].(*ast.FuncDecl).Type
			if unused[sig] != ((live|signatures)>>i&1 == 0) {
				t.Fatalf("edges %x roots %08b: wrong signature reachability for %d", edges, roots, i)
			}
			if unused[body] != (live>>i&1 == 0) {
				t.Fatalf("edges %x roots %08b: wrong reachability for %d, live %08b", edges, roots, i, live)
			}
		}
	})
}

// A selector in an unused function requires a package declaration
// only if the compiler can omit it. Methods always keep signatures.
func TestOwnershipSignatureRoots(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"main.go": `package main
import "bridge"
func main(){bridge.Live()}`,
		"bridge.go": `package bridge
import ("leaf"; "other")
func Live(){leaf.Answer()}
func hidden(){leaf.Answer(); leaf.Unused().Read(); other.Dead()}`,
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0666); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		path           string
		standard, keep bool
	}{
		{"unsafe", false, true},
		{"runtime", true, true},
		{"internal/race", true, true},
		{"runtime", false, false},
		{"internal/race", false, false},
		{"math", true, false},
	} {
		var app, bridge, leaf, other, dep Package
		app.Dir, app.Name, app.GoFiles = dir, "main", []string{"main.go"}
		bridge.Dir, bridge.Name, bridge.GoFiles = dir, "bridge", []string{"bridge.go"}
		leaf.Name, leaf.Standard, other.Name = "leaf", tc.standard, "other"
		app.Internal.RawImports = []string{"bridge"}
		app.Internal.Imports = []*Package{&bridge}
		bridge.Internal.RawImports = []string{"leaf", "other"}
		bridge.Internal.Imports = []*Package{&leaf, &other}
		leaf.Internal.RawImports = []string{tc.path}
		leaf.Internal.Imports = []*Package{&dep}
		ownershipRoots([]*Package{&app}, map[*Package]bool{&app: true, &bridge: true, &leaf: true, &other: true})
		want := "ownershiproots"
		if tc.keep {
			want += " @Unused"
		}
		want += " Answer"
		if leaf.Internal.OwnershipRoots != want+"\n" || other.Internal.OwnershipRoots != "ownershiproots\n" {
			t.Errorf("import %s (standard %t): roots %q, %q, want %q and no roots for other", tc.path, tc.standard, leaf.Internal.OwnershipRoots, other.Internal.OwnershipRoots, want)
		}
	}
}

// The driver deliberately cannot disambiguate receivers. Compute the
// closure of the possible methods directly over the individual bodies.
// A live selector reaches every receiver with that method spelling.
func FuzzOwnershipMethodBodies(f *testing.F) {
	f.Add([]byte{1, 3, 0, 2}, byte(1))
	f.Add([]byte{2, 3, 1, 7, 4, 6, 5, 0}, byte(8))
	f.Add([]byte{4, 3, 2, 1}, byte(0))
	f.Fuzz(func(t *testing.T, data []byte, roots byte) {
		const n = 8
		if len(data) > n*n {
			return
		}
		var reach [n]byte
		var bodies [n]*ast.BlockStmt
		file := new(ast.File)
		var live byte
		selected := make(map[string]bool)
		name := func(i int) string { return string(rune('a' + i/2)) }
		group := func(i int) byte { return 3 << (i &^ 1) }
		for i := range n {
			reach[i] = 1 << i
			if roots>>i&1 != 0 {
				selected["."+name(i)] = true
				live |= group(i)
			}
			recv := &ast.FieldList{List: []*ast.Field{{Type: ast.NewIdent(string(rune('A' + i)))}}}
			bodies[i] = new(ast.BlockStmt)
			file.Decls = append(file.Decls, &ast.FuncDecl{Name: ast.NewIdent(name(i)), Recv: recv, Type: &ast.FuncType{Params: new(ast.FieldList)}, Body: bodies[i]})
		}
		for i, v := range data {
			src, dst := i%n, int(v)%n
			reach[src] |= group(dst)
			selector := &ast.SelectorExpr{X: ast.NewIdent("s"), Sel: ast.NewIdent(name(dst))}
			bodies[src].List = append(bodies[src].List, &ast.ExprStmt{X: &ast.CallExpr{Fun: selector}})
		}
		for k := range n {
			for i := range n {
				if reach[i]>>k&1 != 0 {
					reach[i] |= reach[k]
				}
			}
		}
		for i := range n {
			if live>>i&1 != 0 {
				live |= reach[i]
			}
		}
		var syntax ownershipSyntax
		unused := syntax.unusedBodies([]ownershipFile{{File: file}}, selected)
		for i, body := range bodies {
			if unused[body] != (live>>i&1 == 0) {
				t.Fatalf("edges %x roots %08b: wrong reachability for %d, live %08b", data, roots, i, live)
			}
		}
	})
}

func TestOwnershipLinknames(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want []string
	}{
		{"//go:linkname fn", []string{"fn"}},
		{"//go:linkname varName pkg.Name\r\n//go:linknamestd π other.π\n", []string{"varName", "π"}},
		{"//go:linkname a p.a\n//go:linkname a p.a", []string{"a"}},
		{"//go:linkname", nil},
		{"//go:linkname a b c", nil},
		{"//go:linkname *invalid p.target", nil},
		{"//go:linknamefuture fn", nil},
		{"// comment //go:linkname fn", nil},
	} {
		linked := make(map[string]bool)
		if ok := ownershipLinknames([]byte(tc.src), linked); ok != (tc.want != nil) {
			t.Errorf("%q: recognized = %v", tc.src, ok)
		} else if ok {
			if len(linked) != len(tc.want) {
				t.Errorf("%q: linked %v, want %v", tc.src, linked, tc.want)
			}
			for _, name := range tc.want {
				if !linked[name] {
					t.Errorf("%q: missing %s", tc.src, name)
				}
			}
		}
	}
}

// A package function and a method can have the same spelling. Neither
// requires the other's implementation. The local body walk can retain multiple
// receivers without requesting any method of the same name from leaf.
func TestOwnershipBodyNamespaces(t *testing.T) {
	for _, tc := range []struct{ name, call, want string }{
		{"function", "bridge.Read()", "Function"},
		{"selector", "bridge.S(0).Read()", "First"},
		{"local selector", "bridge.Use()", "First Second"},
		{"unresolved", "x:=unknown();x.Read();_=bridge.S(0)", "First Second"},
		{"two receivers", "var a bridge.S;var b bridge.T;a.Read();b.Read()", "First Second"},
		{"method expression", "_=bridge.S.Read", "First"},
		{"both", "bridge.S(0).Read(); bridge.Read()", "First Function"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := ownershipTestFile(t)
			leaf := file("leaf", "type T int;func(T) Read(){}")
			bridge := file("bridge", `import "leaf"
type S int
type T int
func Read(){leaf.Function()}
func (S) Read(){leaf.First()}
func (*T) Read(){leaf.Second()}
func Use(){S(0).Read()}`, leaf)
			app := file("main", `import "bridge"
func main(){`+tc.call+`}`, bridge)
			ownershipRoots([]*Package{app}, map[*Package]bool{app: true, bridge: true, leaf: true})
			if got, want := leaf.Internal.OwnershipRoots, "ownershiproots "+tc.want+"\n"; got != want {
				t.Errorf("leaf roots %q, want %q", got, want)
			}
		})
	}
}

func TestOwnershipDirectives(t *testing.T) {
	for _, tc := range []struct {
		src  string
		keep bool
	}{
		{"//go:build linux && amd64\n\npackage app", false},
		{"//go:build\tlinux\n// +build linux\n", false},
		{"//go:build !windows\npackage app\n//go:noinline\nfunc f(){}", true},
		{"//go:build linux\n//go:linkname x y.x", true},
		{"//go:buildfuture x", true},
		{"//go:linknamestd name pkg.name\n//go:build linux", true},
	} {
		if ownershipDirectives([]byte(tc.src)) != tc.keep {
			t.Errorf("%q: want keep %t", tc.src, tc.keep)
		}
	}
}

func TestOwnershipDeclarationScopes(t *testing.T) {
	for _, tc := range []struct{ name, extra, want string }{
		{"alias", "", "Live"},
		{"sibling", "func F(v int){ x:=S(v); x.Load() }", "Live"},
		{"shadow", "func init(){ x:=S(0); x.Load() }", "Hidden Live"},
		{"parameter", "//go:noinline\nfunc F(x S){ x.Load() }", "Hidden Live"},
		{"literal", `const text = "//go:noinline"`, "Live"},
		{"directive", "//go:noinline\n\nfunc F(){ leaf.Extra() }", "Extra Live"},
		{"line", "//go:noinline\n//line generated.go:200\nfunc F(){ leaf.Extra() }", "Extra Live"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := ownershipTestFile(t)
			leaf := file("leaf", "type T int;func(T) Load(){}")
			source := file("source", "")
			bridge := file("bridge", `import ("leaf"; x "source")
type S int
func (S) Load(){ leaf.Hidden() }
//go:noinline
func Use(){ x.Load(); leaf.Live() }
`+tc.extra, leaf, source)
			app := file("main", `import "bridge";func main(){bridge.Use()}`, bridge)
			ownershipRoots([]*Package{app}, map[*Package]bool{app: true, bridge: true, leaf: true, source: true})
			if got, want := leaf.Internal.OwnershipRoots, "ownershiproots "+tc.want+"\n"; got != want {
				t.Errorf("leaf roots %q, want %q", got, want)
			}
		})
	}
}
