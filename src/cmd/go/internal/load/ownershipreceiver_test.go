// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package load

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"strings"
	"testing"
)

func TestOwnershipReceiverRoots(t *testing.T) {
	for _, tc := range []struct{ name, src, root string }{
		{"var", "func f(){var v a.Record;v.Step()}", "Record.Step"},
		{"typed declaration", "func f(){var v *a.Record=&a.Record{};v.Step()}", "Record.Step"},
		{"factory", "func f(){v:=a.New();v.Step()}", "Record.Step"},
		{"private factory", "func f(){a.Private().Step()}", "hidden.Step"},
		{"nested", "func f(){var v a.Record;func(){v.Step()}()}", "Record.Step"},
		{"parameter", "func f(v *a.Record){v.Step()}", "Record.Step"},
		{"result", "func f()(v a.Record){v.Step();return}", "Record.Step"},
		{"literal", "func f(){(&a.Record{}).Step()}", "Record.Step"},
		{"expression", "func f(){_=(*a.Record).Step}", "Record.Step"},
		{"field", "func f(){var v a.Container;v.Item.Step()}", ".Step"},
		{"promoted", "func f(){var v a.Container;v.Step()}", ".Step"},
		{"interface", "func f(v a.Runner){v.Step()}", ".Step"},
		{"alias", "func f(v a.Alias){v.Step()}", ".Step"},
		{"generic result", "func f(){v:=a.Copy(a.Record{});v.Step()}", ".Step"},
		{"shadow", "func f(v *a.Record){if true {v:=b.Other{};v.Step()}}", ".Step"},
		{"short", "func f(v *a.Record){v,x:=v,2;_=x;v.Step()}", ".Step"},
		{"range", "func f(v *a.Record){for _,v:=range []b.Other{}{v.Step()}}", ".Step"},
		{"type switch", "func f(v *a.Record,x any){switch v:=x.(type){case b.Other:v.Step()}}", ".Step"},
		{"closure", "func f(v *a.Record){func(v b.Other){v.Step()}(b.Other{})}", ".Step"},
		{"sibling", "var v b.Other;func f(){{var v a.Record;_=v};v.Step()}", ".Step"},
		{"initializer", "var v b.Other;func f(){var v a.Record=convert(v.Step());_=v}", ".Step"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pkg := ownershipTestFile(t)
			a := pkg("a", `type Record struct{};type Spare int;type Alias = Record
type Container struct{ *Record;Item *Record }
type Runner interface{Step()int}
type hidden int
func (*Record) Step()int{return 1}
func (Spare) Step()int{return 2}
func (hidden) Step()int{return 3}
func New()*Record{return &Record{}}
func Private()hidden{return 1}
func Copy[T any](v T)T{return v}`)
			b := pkg("b", "type Other int;func(Other) Step()int{return 9}")
			app := pkg("main", `import("a";"b");var _ b.Other;`+tc.src, a, b)
			ownershipRoots([]*Package{app}, map[*Package]bool{app: true, a: true, b: true})
			methods := func(p *Package) string {
				var names []string
				for _, name := range strings.Fields(p.Internal.OwnershipRoots) {
					if strings.HasSuffix(name, ".Step") {
						names = append(names, name)
					}
				}
				return strings.Join(names, " ")
			}
			if got := methods(a); got != tc.root {
				t.Errorf("first package methods %q, want %q", got, tc.root)
			}
			want := ""
			if tc.root == ".Step" {
				want = tc.root
			}
			if got := methods(b); got != want {
				t.Errorf("second package methods %q, want %q", got, want)
			}
		})
	}
}

// A method can reach code through another argument as well as its
// result. Keep those paths separate even when a second receiver
// declares a method with the same name.
func TestOwnershipLocalReceivers(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		fallback  bool
	}{
		{"conversion", "func f(){local(1).Step()}", false},
		{"expression", "func f(){_ = local.Step}", false},
		{"factory", "func New() local {return 1};func f(){New().Step()}", false},
		{"parameter", "func f(v *local){v.Step()}", false},
		{"shadow", "func f(local func(int) a.A){local(1).Step()}", true},
		{"alias", "type alias = a.A;func f(){alias(1).Step()}", true},
		{"local type", "func f(){type local = a.A;local(1).Step()}", true},
		{"type parameter", "func f[local interface{Step()}](x local){x.Step()}", true},
		{"receiver parameter", "type r[T interface{Step()}] struct{};func(r[local]) f(x local){x.Step()}", true},
		{"interface", "type it interface{Step()};func f(x it){x.Step()}", true},
		{"indirect", "func f(){local(1).Next().Step()}", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pkg := ownershipTestFile(t)
			a := pkg("a", "type A int;func(A)Step(){}")
			app := pkg("main", `import "a"
type local int
func(local) Step(){}
func(local) Next() a.A{return 1}
`+tc.src, a)
			ownershipRoots([]*Package{app}, map[*Package]bool{app: true, a: true})
			if got := a.Internal.OwnershipRoots; strings.Contains(got, ".Step") != tc.fallback {
				t.Errorf("dependency roots %q, want conservative selection %t", got, tc.fallback)
			}
		})
	}
}

func TestOwnershipReceiverEffects(t *testing.T) {
	pkg := ownershipTestFile(t)
	arg := pkg("arg", "type V int; func(V) A(){}; func(V) B(){}")
	left := pkg("left", "type V int; func(V) Current(){}")
	right := pkg("right", "type V int; func(V) Current(){}")
	api := pkg("api", `import("left";"right")
type Left int;type Right int
func(Left) Choose(v any)left.V{if y,ok:=v.(interface{A()});ok{y.A()};return 1}
func(Right) Choose(v any)right.V{if y,ok:=v.(interface{B()});ok{y.B()};return 2}`, left, right)
	app := pkg("main", `import("api";"arg")
func main(){var x api.Left; x.Choose(arg.V(1)).Current()}`, api, arg)
	ownershipRoots([]*Package{app}, map[*Package]bool{app: true, api: true, arg: true, left: true, right: true})
	for p, want := range map[*Package]string{
		api:   "Left Left.Choose",
		arg:   ".A V",
		left:  ".Current V",
		right: "V",
	} {
		if got := p.Internal.OwnershipRoots; got != "ownershiproots "+want+"\n" {
			t.Errorf("%s roots %q, want %q", p.Name, got, want)
		}
	}
}

type receiverImporter struct{ pkg *types.Package }

func (i receiverImporter) Import(path string) (*types.Package, error) { return i.pkg, nil }

// Use the upstream type checker as an independent oracle. A conservative
// selector may keep extra bodies but a qualified request must always
// name the actual declaring receiver, including under shadowing.
func FuzzOwnershipReceivers(f *testing.F) {
	const decls = `package ports
type A struct{}
type B struct{}
type Alias = B
type Embedded struct{A}
type Reader interface { Read() }
func(A) Read(){}
func(*B) Read(){}
func Send(x any) {}
func NewA() A {return A{}}
func NewB() *B {return &B{}}`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "ports.go", decls, parser.SkipObjectResolution)
	if err != nil {
		f.Fatal(err)
	}
	target, err := new(types.Config).Check("ports", fset, []*ast.File{file}, nil)
	if err != nil {
		f.Fatal(err)
	}
	dep := new(Package)
	dep.Name = "ports"
	graph := make(templateGraph)
	graph.record(dep, file, nil, nil)
	client := new(Package)
	client.Name = "client"
	const local = `package client
import p "ports"
type A int
func(A) Read(){}
func New() A {return 0}
`
	localFile, err := parser.ParseFile(fset, "local.go", local, parser.SkipObjectResolution)
	if err != nil {
		f.Fatal(err)
	}
	graph.record(client, localFile, nil, nil)
	for _, seed := range [][]byte{{0}, {1, 0, 1}, {2, 4, 5, 1}, {3, 2, 1, 3}, {5, 7, 9}, {6, 1, 4, 5}, {7, 2, 3}, {8, 10}, {9, 11, 12}, {10, 13}, {11, 14, 15}, {12, 15, 16}, {13, 16, 17}} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, steps []byte) {
		if len(steps) == 0 || len(steps) > 32 {
			return
		}
		const head = local + `var x p.A
func use(){`
		declarations := []string{"x:=p.NewA()", "var x p.B", "x:=p.NewB()", "var x p.Alias", "var x p.Embedded", "var x p.Reader=p.NewA()", "var x *p.B=p.NewB()", "x:=&p.B{}", "x:=A(1)", "var x A", "x:=New()", "original:=A(1);x:=original", "a:=p.NewB();b:=a;x:=b", "var a p.Reader=p.NewA(); x:=a"}
		actions := []string{"x.Read()", "_=x.Read", "p.NewA().Read()", "p.NewB().Read()", "func(){x.Read()}()", "{x:=p.NewB();x.Read()}", "for _,x:=range []p.A{{}}{x.Read()}", "func(x p.B){x.Read()}(p.B{})", "if x:=p.NewA();true{x.Read()}", "_=(*p.B).Read", "A(1).Read()", "{type A=p.B;var y A;y.Read()}", "func(A func()p.A){A().Read()}(p.NewA)", "New().Read()", "{y:=x;z:=y;z.Read();p.Send(z)}", "p.Send(x)", "{type A=p.B;var y A;p.Send(y)}", "func(A func()p.A){p.Send(A())}(p.NewA)"}
		src := head + declarations[int(steps[0])%len(declarations)] + ";x.Read();"
		for _, step := range steps[1:] {
			src += actions[int(step)%len(actions)] + ";"
		}
		src += "}"
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "client.go", src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		info := types.Info{Types: make(map[ast.Expr]types.TypeAndValue), Selections: make(map[*ast.SelectorExpr]*types.Selection)}
		cfg := types.Config{Importer: receiverImporter{target}}
		checked, err := cfg.Check("client", fset, []*ast.File{file}, &info)
		if err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		syn := ownershipSyntax{pkg: client}
		syn.index(file, map[string]*Package{"ports": dep})
		// For any narrowed call, verify that a local type carrying
		// methods remains visible to the called package. An interface
		// parameter can carry a different dynamic type entirely.
		for n := range ast.Preorder(file) {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				continue
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Send" || syn.inputs[sel] == nil {
				continue
			}
			scope := graph.receiverScope(client, templateFunc{dep, "Send"}, syn.inputs[sel])
			if scope == nil {
				continue
			}
			typ := info.TypeOf(call.Args[0])
			if types.IsInterface(typ) {
				t.Fatalf("closed source for interface %v in %s", typ, src)
			}
			if ptr, ok := typ.(*types.Pointer); ok {
				typ = ptr.Elem()
			}
			if named, ok := types.Unalias(typ).(*types.Named); ok && named.Obj().Pkg() == checked && !scope.types[templateFunc{client, named.Obj().Name()}] {
				t.Fatalf("missing local type %v in %s", named, src)
			}
		}
		for site, source := range syn.receivers {
			method, ok := graph.methodRoot(receiverRequest{source, "." + site.Sel.Name})
			if !ok {
				continue
			}
			sel := info.Selections[site]
			if sel == nil {
				t.Fatalf("unresolved selector %s in %s", site.Sel.Name, src)
			}
			fn, ok := sel.Obj().(*types.Func)
			if !ok {
				t.Fatalf("non-method %v in %s", sel, src)
			}
			recv := fn.Signature().Recv().Type()
			if ptr, ok := recv.(*types.Pointer); ok {
				recv = ptr.Elem()
			}
			name := types.Unalias(recv).(*types.Named).Obj()
			owner := map[*types.Package]*Package{target: dep, checked: client}
			if method.pkg != owner[name.Pkg()] || method.name != name.Name()+"."+fn.Name() {
				t.Fatalf("request %s, selected %v in %s", method.name, fn, src)
			}
		}
	})
}
