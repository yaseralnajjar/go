// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	gotypes "go/types"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"cmd/compile/internal/lifetime"
)

// Conversions let a word refer to storage that was made with another type.
// TestAliases checks that the analysis still finds the storage through it,
// for pairs of types that go/types says are possible.

const aliasDecls = `package x

type N struct { next *N; v int }
type M N
type T1 struct { a *N "x:1" }
type T2 struct { a *N "y:2" }
type PN *N
type A4 [4]N
type SN []N
type C chan *N
type CR <-chan *N
type CS chan<- *N
type F func(*N) *N
type MP map[string]*N
type St string
type MyB byte
type B []byte
type I int
type W[T any] struct { next *W[T]; v T }
type WN W[*N]
type Big struct {
	pre *N
	n   N
	arr [8]N
	in  struct{ z [3]M }
	sl  []N
	c   chan *N
	m   map[string]*N
	f   func(*N) *N
}

func as[T any](x any) T { return x.(T) }
`

// aliasTypes has types of one word, and expressions for new storage of these
// types. The expressions can use k, a *N, and a, a string.
var aliasTypes = []struct{ typ, make string }{
	{"*N", "new(N)"},
	{"*M", "new(M)"},
	{"PN", "PN(new(N))"},
	{"*T1", "new(T1)"},
	{"*T2", "new(T2)"},
	{"*struct{a *N}", "new(struct{a *N})"},
	{"*W[*N]", "new(W[*N])"},
	{"*WN", "new(WN)"},
	{"*[4]N", "new([4]N)"},
	{"*A4", "new(A4)"},
	{"*[2]N", "new([2]N)"},
	{"[]N", "make([]N, 8)"},
	{"SN", "make(SN, 8)"},
	{"[]M", "make([]M, 8)"},
	{"[][2]N", "make([][2]N, 8)"},
	{"*[3][2]N", "new([3][2]N)"},
	{"[][]N", "make([][]N, 8)"},
	{"*[2][]N", "new([2][]N)"},
	{"[]*N", "make([]*N, 8)"},
	{"*[2]*N", "new([2]*N)"},
	{"[]struct{a *N \"x:1\"}", "make([]struct{a *N \"x:1\"}, 8)"},
	{"*[2]struct{a *N}", "new([2]struct{a *N})"},
	{"chan *N", "make(chan *N, 1)"},
	{"<-chan *N", ""},
	{"chan<- *N", ""},
	{"C", "make(C, 1)"},
	{"CR", ""},
	{"CS", ""},
	{"func(*N) *N", "func(q *N) *N { return k }"},
	{"F", "F(func(q *N) *N { return k })"},
	{"map[string]*N", "make(map[string]*N)"},
	{"MP", "make(MP)"},
	{"string", "a + \"x\""},
	{"St", "St(a) + \"x\""},
	{"[]byte", "make([]byte, 8)"},
	{"B", "make(B, 8)"},
	{"[]MyB", "make([]MyB, 8)"},
	{"*[4]byte", "new([4]byte)"},
	{"*int", "new(int)"},
	{"*I", "new(I)"},
}

// aliasParts has expressions for parts of s, storage of a larger type.
var aliasParts = []struct {
	typ, make string
	exprs     []string
}{
	{"*Big", "new(Big)", []string{
		"&s.n", "(*M)(&s.n)", "s.arr[2:6]", "(*[2]N)(s.arr[2:4])", "&s.arr", "(*A4)(s.arr[:])", "&s.arr[1]",
		"&s.in.z[1]", "s.in.z[:]", "(*[2]M)(s.in.z[:])", "&s.in", "&s.in.z", "&s.sl", "(*SN)(&s.sl)", "&s.c",
		"(*C)(&s.c)", "&s.m", "(*MP)(&s.m)", "&s.f", "(*F)(&s.f)", "&s.pre", "&s.n.v", "(*I)(&s.n.v)",
	}},
	{"[]Big", "make([]Big, 3)", []string{"&s[1].n", "s[1].arr[:]", "(*[2]N)(s[1].arr[:])", "(*[2]Big)(s)", "s[1:]", "&s[1].sl"}},
	{"[][4]N", "make([][4]N, 3)", []string{"s[1][:]", "(*[2]N)(s[1][:])", "&s[1]", "&s[1][1]", "(*[2][4]N)(s)"}},
	{"*[4]N", "new([4]N)", []string{"s[:]", "(*[2]N)(s[1:3])", "(*[1]N)(s[1:3])", "&s[2]", "(*M)(&s[2])", "(*[0]N)(s[:])"}},
	{"*[2][2]N", "new([2][2]N)", []string{"s[:]", "&s[1]", "s[1][:]", "(*[1][2]N)(s[:])", "(*[1]N)(s[1][:])"}},
	{"*[8]byte", "new([8]byte)", []string{"s[:]", "(*[4]byte)(s[:])", "B(s[:])"}},
}

// aliasForms has ways in which a function gets p from EXPR, a word of type
// TYP that refers to the storage of s, of type STYP. NUM is unique.
var aliasForms = []struct{ name, decls, body string }{
	{"variable", "", "p := EXPR"},
	{"asserted", "", "var x any = EXPR; p := x.(TYP); x = nil"},
	{"assertedInCallee", "func asNUM(x any) TYP { return x.(TYP) }", "p := asNUM(EXPR)"},
	{"assertedInGeneric", "", "p := as[TYP](EXPR)"},
	{"stored", "type boxNUM struct { f TYP }\nfunc putNUM(a, b *boxNUM, c TYP) TYP { a.f = c; return b.f }",
		"var p TYP; { var x boxNUM; p = putNUM(&x, &x, EXPR) }"},
	{"convertedAndStored", "type bocNUM struct { f TYP }\nfunc puuNUM(a, b *bocNUM, s STYP) TYP { a.f = EXPR; return b.f }",
		"var p TYP; { var x bocNUM; p = puuNUM(&x, &x, s) }"},
}

type alias struct{ styp, make, typ, expr string }

func TestAliases(t *testing.T) {
	var b strings.Builder
	b.WriteString(aliasDecls)
	line := strings.Count(aliasDecls, "\n") + 1
	add := func(format string, args ...any) (at int) {
		s := fmt.Sprintf(format, args...) + "\n"
		b.WriteString(s)
		at = line
		line += strings.Count(s, "\n")
		return at
	}
	type probe struct {
		alias
		form string
	}
	probes := make(map[int]probe) // by the line that makes the storage
	num := 0
	for _, x := range findAliases(t) {
		null := "nil"
		if x.typ == "string" || x.typ == "St" {
			null = `""`
		}
		add("func use%d(p %s) bool { return p == %s }", num, x.typ, null)
		for _, form := range aliasForms {
			r := strings.NewReplacer("STYP", x.styp, "TYP", x.typ, "EXPR", x.expr, "NUM", strconv.Itoa(num))
			add("%s", r.Replace(form.decls))
			add("func %s%d(k *N, a string) bool {", form.name, num)
			probes[add("\ts := %s", x.make)] = probe{x, form.name}
			add("\t%s", r.Replace(form.body))
			if x.styp == "string" || x.styp == "St" {
				add("\ts = \"\"")
			} else {
				add("\ts = nil")
			}
			add("\treturn use%d(p)\n}", num)
		}
		num++
	}
	file := filepath.Join(t.TempDir(), "x.go")
	if err := os.WriteFile(file, []byte(b.String()), 0o666); err != nil {
		t.Fatal(err)
	}
	out, _ := lifetime.Compile(t, "-p=x", "-d=lifetime=2", file)

	// The storage is in use until the function returns. The analysis must
	// either know that, or see that p takes over as the owner.
	right := regexp.MustCompile(`: (bounded: |unique; released at exit( if still owned)?(; in the frame)?$)`)
	reports := regexp.MustCompile(`x\.go:(\d+):\d+: lifetime: (.*)`)
	seen := make(map[int]bool)
	for _, m := range reports.FindAllStringSubmatch(string(out), -1) {
		n, _ := strconv.Atoi(m[1])
		p, ok := probes[n]
		if !ok {
			continue
		}
		seen[n] = true
		if !right.MatchString(m[2]) {
			t.Errorf("%s: %s, made as %s, in use as %s = %s: %s", p.form, p.styp, p.make, p.typ, p.expr, m[2])
		}
	}
	for n, p := range probes {
		if !seen[n] {
			t.Errorf("%s: no report for %s, made as %s", p.form, p.styp, p.make)
		}
	}
	t.Logf("%d pairs of types, %d functions", num, len(probes))
}

// findAliases returns the pairs of types from aliasTypes that a sequence of
// conversions leads between, and the parts in aliasParts.
func findAliases(t *testing.T) (list []alias) {
	var b strings.Builder
	b.WriteString(aliasDecls)
	for i, x := range aliasTypes {
		fmt.Fprintf(&b, "var v%d %s\n", i, x.typ)
	}
	for i, x := range aliasParts {
		for j, e := range x.exprs {
			fmt.Fprintf(&b, "func p%d_%d(s %s) { r := %s; _ = r }\n", i, j, x.typ, e)
		}
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "x.go", b.String(), 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &gotypes.Info{Defs: make(map[*ast.Ident]gotypes.Object)}
	pkg, err := new(gotypes.Config).Check("x", fset, []*ast.File{f}, info)
	if err != nil {
		t.Fatal(err)
	}

	isString := func(t gotypes.Type) bool {
		b, ok := t.Underlying().(*gotypes.Basic)
		return ok && b.Info()&gotypes.IsString != 0
	}
	all := make([]gotypes.Type, len(aliasTypes))
	for i := range all {
		all[i] = pkg.Scope().Lookup(fmt.Sprintf("v%d", i)).Type()
	}
	for i, from := range aliasTypes {
		if from.make == "" {
			continue
		}
		exprs := map[int]string{i: "s"}
		for work := []int{i}; len(work) != 0; work = work[1:] {
			for k, to := range all {
				from := all[work[0]]
				// Conversions between strings and slices make a copy.
				if exprs[k] == "" && gotypes.ConvertibleTo(from, to) && isString(from) == isString(to) {
					exprs[k] = fmt.Sprintf("(%s)(%s)", aliasTypes[k].typ, exprs[work[0]])
					work = append(work, k)
				}
			}
		}
		for k, to := range aliasTypes {
			if e := exprs[k]; e != "" {
				list = append(list, alias{from.typ, from.make, to.typ, e})
			}
		}
	}

	results := make(map[string]gotypes.Type)
	for id, obj := range info.Defs {
		if id.Name == "r" {
			line := fset.Position(id.Pos()).Line
			results[strings.Split(b.String(), "\n")[line-1]] = obj.Type()
		}
	}
	unqualified := func(*gotypes.Package) string { return "" }
	for i, x := range aliasParts {
		for j, e := range x.exprs {
			typ := results[fmt.Sprintf("func p%d_%d(s %s) { r := %s; _ = r }", i, j, x.typ, e)]
			list = append(list, alias{x.typ, x.make, gotypes.TypeString(typ, unqualified), e})
		}
	}
	return list
}
