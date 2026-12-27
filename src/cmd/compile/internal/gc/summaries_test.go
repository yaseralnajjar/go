// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gc_test

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"internal/testenv"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// splitZero divides testdata/zero.go into a package lib, which has the types
// and the functions that create or borrow storage, and the rest.
func splitZero(t *testing.T) (lib, rest string) {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("testdata", "zero.go"))
	if err != nil {
		t.Fatal(err)
	}
	before, lib, ok1 := strings.Cut(string(src), "\ntype point struct")
	lib, rest, ok2 := strings.Cut("package lib\n\ntype point struct"+lib, "\n// The functions of the table.")
	if !ok1 || !ok2 {
		t.Fatal("zero.go does not have the expected parts")
	}
	rest = strings.Replace(before, "\n//go:linkname ", "\nimport . \"lib\"\n\n//go:linkname ", 1) + "\n//" + rest

	// Export all names of the library, fields included.
	file, err := parser.ParseFile(token.NewFileSet(), "lib.go", lib, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, d := range file.Decls {
		if f, ok := d.(*ast.FuncDecl); ok {
			names = append(names, f.Name.Name)
			continue
		}
		ast.Inspect(d, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.TypeSpec:
				names = append(names, n.Name.Name)
			case *ast.Field:
				for _, id := range n.Names {
					names = append(names, id.Name)
				}
			}
			return true
		})
	}
	name := regexp.MustCompile(`\b(` + strings.Join(names, "|") + `)\b`)
	export := func(src string) string {
		return name.ReplaceAllStringFunc(src, func(s string) string { return strings.ToUpper(s[:1]) + s[1:] })
	}
	return export(lib), export(rest)
}

// packages returns a function that compiles a program of several packages, with
// one setting for each, and returns what the program prints. The list has the
// name and the source of each package, after those that it imports.
func packages(t *testing.T, list ...string) func(settings ...string) string {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("the test has a compiler for linux/amd64")
	}
	testenv.MustHaveGoBuild(t)
	dir := t.TempDir()
	write := func(name, text string) string {
		name = filepath.Join(dir, name)
		if err := os.WriteFile(name, []byte(text), 0o666); err != nil {
			t.Fatal(err)
		}
		return name
	}
	std, err := testenv.Command(t, testenv.GoToolPath(t), "list", "-export", "-deps", "-tags=goownership.nogc,goownership.heap",
		"-f", "{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}", "runtime").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	config := string(std) + "\n"
	for i := 0; i < len(list); i += 2 {
		write(list[i]+".go", list[i+1])
		config += "packagefile " + list[i] + "=" + filepath.Join(dir, list[i]+".a") + "\n"
	}
	importcfg := write("importcfg", config)
	return func(settings ...string) string {
		t.Helper()
		for i, setting := range settings {
			name := filepath.Join(dir, list[2*i])
			if out, err := compile(t, name+".a", "-p="+list[2*i], setting, "-pack", "-importcfg="+importcfg, name+".go"); err != nil {
				t.Fatalf("compile %s with %s: %v\n%s", list[2*i], setting, err, out)
			}
		}
		exe := filepath.Join(dir, "main.exe")
		link := testenv.Command(t, testenv.GoToolPath(t), "tool", "link", "-importcfg="+importcfg, "-o", exe, filepath.Join(dir, "main.a"))
		if out, err := link.CombinedOutput(); err != nil {
			t.Fatalf("link: %v\n%s", err, out)
		}
		cmd := testenv.Command(t, exe)
		cmd.Env = append(cmd.Environ(), "GODEBUG=clobberfree=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("run with %q: %v\n%.4000s", settings, err, out)
		}
		return string(out)
	}
}

// TestLifetimeSummaries checks that a program in two packages, whose calls
// between them hand over storage, releases everything if the export data says
// who is responsible, and not otherwise. It also checks that a compiler without
// the setting can read such export data.
func TestLifetimeSummaries(t *testing.T) {
	lib, rest := splitZero(t)
	run := packages(t, "lib", lib, "main", rest)
	const none, setting = "-d=lowerlifetime=0", "-d=lowerlifetime=2"
	want := run(none, none)
	total, _, _ := strings.Cut(want[strings.LastIndex(want, "total "):], " and ")
	if got := run(setting, none); !strings.Contains(got, total+" and ") {
		t.Errorf("without releases in main:\n%s\nwant:\n%s", got, total)
	}
	if got := run(none, setting); !strings.Contains(got, total+" and ") || strings.HasSuffix(got, " and 0 objects\n") {
		t.Errorf("without summaries:\n%s\nwant:\n%s and some objects", got, total)
	}
	if got, want := run(setting, setting), total+" and 0 objects\n"; got != want {
		t.Errorf("with summaries:\n%s\nwant:\n%s", got, want)
	}
}

// The bodies of the functions that the other two packages declare.
const linkedBodies = `package lib

import _ "unsafe"

type Point struct {
	X, Y int
	Next *Point
}

var Kept *Point

func Clear() { Kept = nil }

//go:linkname fresh
func fresh(n int) *Point { return &Point{X: n, Y: n + 1} }

//go:linkname sum
func sum(p *Point) int { return p.X + p.Y }

//go:linkname pushed main.pulled
func pushed(p *Point) *Point { return p.Next }

//go:linkname keep
func keep(p *Point) { Kept = p }

//go:linkname chain
func chain(p, q *Point) { p.Next = q }

// The declarations in main have other types.

//go:linkname same
func same(p *Point) *Point { return p }

//go:linkname second
func second(p, q *Point) *Point { return q }

// The declaration in main does not name the function, but its symbol.

//go:linkname first elsewhere.first
func first(p, q *Point) *Point { return p }

func Use() int { return first(new(Point), nil).X }

// Nothing says that another package may use this one.

func unmarked(n int) *Point { return &Point{X: n} }

func Unmarked() *Point { return unmarked(0) }
`

const linkedMiddle = `package mid

import "lib"
import _ "unsafe"

//go:linkname Fresh lib.fresh
func Fresh(n int) *lib.Point
`

const linkedMain = `package main

import (
	"lib"
	"mid"
	"unsafe"
)

type point = lib.Point

//go:linkname ownlive runtime.ownlive
func ownlive() (objects, bytes int64)

//go:linkname fresh lib.fresh
func fresh(n int) *point

//go:linkname sum lib.sum
func sum(p *point) int

//go:linkname pulled
func pulled(p *point) *point

//go:linkname keep lib.keep
func keep(p *point)

//go:linkname chain lib.chain
func chain(p, q *point)

//go:linkname same lib.same
func same(p *point) uintptr

type other struct {
	x, y int
	next *other
}

//go:linkname second lib.second
func second(p *point, q *other) *point

//go:linkname first elsewhere.first
func first(p, q *point) *point

//go:linkname unmarked lib.unmarked
func unmarked(n int) *point

func leaves(name string, f func(int) int) {
	total := f(0)
	before, _ := ownlive()
	for i := range 10 {
		total += f(i)
	}
	lib.Clear()
	after, _ := ownlive()
	println(name, total, "leaves", after-before)
}

func main() {
	leaves("fresh", func(n int) int { return fresh(n).Y })
	leaves("middle", func(n int) int { return mid.Fresh(n).Y })
	leaves("sum", func(n int) int { return sum(&point{X: n, Y: n}) })
	leaves("pulled", func(n int) int { p := &point{X: n}; pulled(p); return p.X })
	leaves("keep", func(n int) int { keep(&point{X: n}); return lib.Kept.X })
	leaves("chain", func(n int) int { p := &point{X: n}; chain(p, &point{X: 1}); return p.Next.X })
	leaves("same", func(n int) int { p := &point{X: n}; x := same(p); q := (*point)(unsafe.Pointer(x)); return q.X })
	leaves("second", func(n int) int { p := second(nil, &other{x: n}); return p.X })
	leaves("first", func(n int) int { p := first(&point{X: n}, &point{X: 1}); return p.X })
	leaves("unmarked", func(n int) int { return unmarked(n).X })
}
`

// TestLifetimeLinkname checks that a function without a body has the summary of
// the function that go:linkname connects it with, provided that the signatures
// have the same words.
func TestLifetimeLinkname(t *testing.T) {
	run := packages(t, "lib", linkedBodies, "mid", linkedMiddle, "main", linkedMain)
	const none, setting = "-d=lowerlifetime=1", "-d=lowerlifetime=2"
	const without = `fresh 56 leaves 10
middle 56 leaves 10
sum 90 leaves 10
pulled 45 leaves 10
keep 45 leaves 10
chain 11 leaves 20
same 45 leaves 10
second 45 leaves 10
first 45 leaves 20
unmarked 45 leaves 10
`
	if got := run(none, none, none); got != without {
		t.Errorf("without releases:\n%s\nwant:\n%s", got, without)
	}
	const with = `fresh 56 leaves 0
middle 56 leaves 0
sum 90 leaves 0
pulled 45 leaves 0
keep 45 leaves 10
chain 11 leaves 10
same 45 leaves 10
second 45 leaves 0
first 45 leaves 0
unmarked 45 leaves 10
`
	if got := run(setting, setting, setting); got != with {
		t.Errorf("with releases:\n%s\nwant:\n%s", got, with)
	}
}

// TestLifetimeAssembly checks that a function that a package has in assembly does
// not have the summary of a Go function for the same symbol in another package.
func TestLifetimeAssembly(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		name = filepath.Join(dir, name)
		if err := os.WriteFile(name, []byte(text), 0o666); err != nil {
			t.Fatal(err)
		}
		return name
	}
	lib := write("lib.go", `package lib

import _ "unsafe"

//go:linkname get p.get
func get(x *int) int { return *x }
`)
	const setting = "-d=lowerlifetime=2,lifetime=1"
	if out, err := compile(t, filepath.Join(dir, "lib.a"), "-p=lib", setting, "-pack", lib); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	file := write("p.go", `package p

import (
	_ "lib"
	_ "unsafe"
)

//go:linkname get
func get(x *int) int

func F(n int) int { x := new(int); *x = n; return get(x) }
`)
	importcfg := write("importcfg", "packagefile lib="+filepath.Join(dir, "lib.a")+"\n")
	symabis := write("symabis", "def p.get ABI0\n")
	for _, test := range []struct {
		args []string
		want string
	}{
		{nil, "lowered: p: 1 sites released, "},
		{[]string{"-symabis=" + symabis}, "lowered: p: 0 sites released, "},
	} {
		out, err := compile(t, filepath.Join(dir, "p.a"), append(test.args, "-p=p", setting, "-pack", "-importcfg="+importcfg, file)...)
		if err != nil {
			t.Fatalf("%v: %v\n%s", test.args, err, out)
		}
		if !strings.Contains(out, test.want) {
			t.Errorf("with flags %v:\n%s\nwant %q", test.args, out, test.want)
		}
	}
}

// TestLifetimeAgain checks that the summaries of a package of the runtime, for
// which the compiler reads all bodies a second time, change neither the code nor
// the messages.
func TestLifetimeAgain(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("the test has a compiler for linux/amd64")
	}
	testenv.MustHaveGoBuild(t)
	dir := t.TempDir()
	std, err := testenv.Command(t, testenv.GoToolPath(t), "list", "-export", "-deps", "-tags=goownership.nogc,goownership.heap",
		"-f", "{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}", "runtime").Output()
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "importcfg")
	if err := os.WriteFile(config, std, 0o666); err != nil {
		t.Fatal(err)
	}
	object := func(file string, args ...string) (obj, export []byte, msg string) {
		t.Helper()
		name, link := filepath.Join(dir, "x.a"), filepath.Join(dir, "x.o")
		out, err := compile(t, name, append(args, "-p=internal/bytealg", "-importcfg="+config, "-linkobj="+link, file)...)
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", file, args, err, out)
		}
		obj, err = os.ReadFile(link)
		if err != nil {
			t.Fatal(err)
		}
		export, err = os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		// Skip the fingerprint of the export data.
		i := bytes.Index(obj, []byte("\x00go120ld"))
		if i < 0 {
			t.Fatal("no object file")
		}
		clear(obj[i+8 : i+16])
		return obj, export, string(out)
	}
	for _, src := range []string{"zero.go", "kept.go", "goroutines.go", "early.go"} {
		data, err := os.ReadFile(filepath.Join("testdata", src))
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, src)
		data = append(data, "\nfunc Exported() { main() }\n\nfunc Same(x *int) *int { return x }\n"...)
		if err := os.WriteFile(file, bytes.Replace(data, []byte("\npackage main\n"), []byte("\npackage bytealg\n"), 1), 0o666); err != nil {
			t.Fatal(err)
		}
		for _, flags := range [][]string{{"-m"}, {"-N", "-l"}, {"-race"}, {"-dynlink"}} {
			obj1, export1, msg1 := object(file, append(flags, "-d=lowerlifetime=0")...)
			obj2, export2, msg2 := object(file, append(flags, "-d=lowerlifetime=2")...)
			if bytes.Equal(export1, export2) {
				t.Errorf("%s with %v: no summaries", src, flags)
			}
			if !bytes.Equal(obj1, obj2) {
				t.Errorf("%s with %v: the object files differ", src, flags)
			}
			if msg1 != msg2 {
				t.Errorf("%s with %v: the messages differ", src, flags)
			}
		}
	}
}

// TestLifetimeExport checks that the setting changes nothing in the export
// data but what it adds for functions: without a function, the packages are
// the same.
func TestLifetimeExport(t *testing.T) {
	dir := t.TempDir()
	object := func(file string, args ...string) []byte {
		t.Helper()
		name := filepath.Join(dir, "x.a")
		if out, err := compile(t, name, append(args, "-p=p", "-linkobj="+os.DevNull, file)...); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	for _, test := range []struct {
		src  string
		same bool
	}{
		{"package p\n\ntype T struct{ p *T }\n\nvar V T\n\ntype I interface{ M() }\n\nfunc F[P any](x P) P { return x }\n", true},
		{"package p\n\ntype T struct{ p *T }\n\nfunc (x *T) M() *T { return x }\n", false},
		{"package p\n\nfunc F(x *int) *int { return x }\n", false},
	} {
		file := writeSource(t, test.src)
		if bytes.Equal(object(file, "-l"), object(file, lowerLifetime)) != test.same {
			t.Errorf("export data is the same: %v, want %v, for\n%s", !test.same, test.same, test.src)
		}
	}
}
