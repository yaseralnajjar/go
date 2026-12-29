// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gc_test

import (
	"bytes"
	"fmt"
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
// the settings for each, and returns what the program prints. The list has the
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
			args := append(strings.Fields(setting), "-p="+list[2*i], "-pack", "-importcfg="+importcfg, name+".go")
			if out, err := compile(t, name+".a", args...); err != nil {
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

import "unsafe"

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

// The analysis leaves this function out because of the defer statement. It returns
// a pointer into the tables of a map.

type header struct {
	used, seed uint64
	tables     **struct {
		counters [16]byte
		group    *struct {
			ctrl  uint64
			slots [8]struct{ key, elem int }
		}
	}
}

func once(yield func() bool) { yield() }

func ElemOf(m map[int]int) *int {
	for range once {
		defer func() {}()
	}
	h := *(**header)(unsafe.Pointer(&m))
	return &(*h.tables).group.slots[0].elem
}

// The result is a map in main. Its tables are those of the operand.

type Header struct {
	used, seed                uint64
	group                     *Point
	dirLen                    int
	depth, shift, writing, ts uint8
	clearSeq                  uint64
}

//go:linkname clone
func clone(h *Header) *Header {
	x := new(Header)
	*x = *h
	return x
}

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

func large(n int) *int {
	m := make(map[int]int)
	for i := range 50 {
		m[i] = n
	}
	return lib.ElemOf(m)
}

// inside returns 1 if the element still has its value, or never had one.
func inside(n int) int {
	p := large(n)
	large(-1)
	if *p == n || *p == 0 {
		return 1
	}
	return 0
}

//go:linkname clone lib.clone
func clone(m map[int]int) map[int]int

func cloned(n int) map[int]int {
	m := map[int]int{1: n}
	if len(clone(m)) != 1 {
		return nil
	}
	return m
}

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
	leaves("inside", inside)
	leaves("clone", func(n int) int { m := cloned(n); cloned(-1); return m[1] })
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
inside 11 leaves 160
clone 45 leaves 60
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
inside 11 leaves 160
clone 45 leaves 60
`
	if got := run(setting, setting, setting); got != with {
		t.Errorf("with releases:\n%s\nwant:\n%s", got, with)
	}
}

const instancesLib = `package lib

type Point struct{ X, Y int }

var Kept *Point

func At(n int) *Point {
	if n < 0 {
		return Kept
	}
	return &Point{X: n}
}

func Or[T any](p *T, n int) *T {
	odd := n
	for i := range 4 {
		odd = odd*3 + 2*i
	}
	if odd%2 == 0 {
		return p
	}
	return new(T)
}
`

const instancesUser = `
import "lib"

func Sum(n int) (total int) {
	for i := range n {
		p := lib.At(i)
		q := lib.Or(lib.Kept, i)
		q.Y++
		total += p.X + q.Y
	}
	return total
}
`

const instancesMain = `package main

import (
	"left"
	"lib"
	"right"
	_ "unsafe"
)

//go:linkname ownlive runtime.ownlive
func ownlive() (objects, bytes int64)

func leaves(name string, f func(int) int) {
	before, _ := ownlive()
	total := f(10)
	after, _ := ownlive()
	println(name, total, lib.Kept.X, "leaves", after-before)
}

func main() {
	lib.Kept = &lib.Point{X: 5}
	leaves("left", left.Sum)
	leaves("right", right.Sum)
}
`

// TestLifetimeInstances checks a function of which two packages have a copy, and
// only one of them is compiled with releases. The linker takes the larger copy, and
// the flag -N makes one large. If that does not tell which results are new storage,
// they leak, but the caller must not take what another function has told for the
// answer.
func TestLifetimeInstances(t *testing.T) {
	run := packages(t, "lib", instancesLib, "left", "package left\n"+instancesUser, "right", "package right\n"+instancesUser, "main", instancesMain)
	const none, setting = "-d=lowerlifetime=1", "-d=lowerlifetime=2"
	for _, test := range []struct{ left, right, want string }{
		{none, none, "left 65 5 leaves 15\nright 90 5 leaves 15\n"},
		{setting, none, "left 65 5 leaves 0\nright 90 5 leaves 15\n"},
		{none, setting, "left 65 5 leaves 15\nright 90 5 leaves 0\n"},
		{setting, none + " -N", "left 65 5 leaves 5\nright 90 5 leaves 15\n"},
		{none + " -N", setting, "left 65 5 leaves 15\nright 90 5 leaves 5\n"},
		{setting, setting, "left 65 5 leaves 0\nright 90 5 leaves 0\n"},
	} {
		if got := run(setting, test.left, test.right, setting); got != test.want {
			t.Errorf("left with %s, right with %s:\n%s\nwant:\n%s", test.left, test.right, got, test.want)
		}
	}
}

const toldLib = `package lib

type Point struct{ X, Y int }

var Kept *Point

func At(n int) *Point {
	if n%2 == 0 {
		return Kept
	}
	return &Point{n, n + 1}
}

//go:noinline
func New(n int) *Point { return &Point{n, n} }

func Again(n int) (p, q *Point, y *int) {
	p = At(n)
	return p, p, &p.Y
}

type Failure struct{ Code int }

func (f *Failure) Error() string { return "failure" }

var errKept error

func Parse(n int) (*Point, error) {
	if n%3 == 0 {
		errKept = &Failure{n}
	}
	switch n % 4 {
	case 0:
		return nil, &Failure{n}
	case 1:
		return nil, errKept
	case 2:
		return Kept, nil
	}
	return &Point{n, n}, nil
}
`

const toldMain = `package main

import (
	"lib"
	_ "unsafe"
)

//go:linkname ownlive runtime.ownlive
func ownlive() (objects, bytes int64)

func leaves(name string, f func(int) int) {
	total := f(0)
	before, _ := ownlive()
	for i := range 12 {
		total += f(i)
	}
	after, _ := ownlive()
	println(name, total, lib.Kept.X, lib.Kept.Y, "leaves", after-before)
}

func at(n int) int { return lib.At(n).X }

// The other results are in use after another point has taken the place of the first.
// So the point can only be released at the end.
func again(n int) int {
	p, q, y := lib.Again(n)
	total := p.X
	p = lib.New(n)
	return total + q.X + *y + p.X
}

// Here it leaks, since the end of the function is too late for all but the last.
func rounds(n int) (total int) {
	for i := range 2 {
		p, q, y := lib.Again(n + i)
		total += p.X
		p = lib.New(i)
		total += q.X + *y + p.X
	}
	return total
}

func parse(n int) int {
	p, err := lib.Parse(n)
	if err != nil {
		return err.(*lib.Failure).Code
	}
	return p.X
}

// The method is not known here, so it may keep the error.
func message(n int) int {
	p, err := lib.Parse(n)
	if err != nil {
		return len(err.Error())
	}
	return p.X
}

func main() {
	lib.Kept = &lib.Point{X: 100, Y: 200}
	leaves("at", at)
	leaves("again", again)
	leaves("rounds", rounds)
	leaves("parse", parse)
	leaves("message", message)
}
`

// TestLifetimeTold checks functions that tell a caller in another package which
// results are new storage. If two results may refer to the same storage, it can
// leak, since the summary does not say whether they do. Of the errors, the four
// that lib keeps in a variable stay in each case.
func TestLifetimeTold(t *testing.T) {
	run := packages(t, "lib", toldLib, "main", toldMain)
	const none, setting = "-d=lowerlifetime=1", "-d=lowerlifetime=2"
	for _, test := range []struct{ lib, main, want string }{
		{none, none, "at 736 100 200 leaves 6\nagain 2980 100 200 leaves 18\nrounds 5445 100 200 leaves 36\nparse 345 100 200 leaves 10\nmessage 370 100 200 leaves 10\n"},
		{none, setting, "at 736 100 200 leaves 6\nagain 2980 100 200 leaves 6\nrounds 5445 100 200 leaves 12\nparse 345 100 200 leaves 10\nmessage 370 100 200 leaves 10\n"},
		{setting, setting, "at 736 100 200 leaves 0\nagain 2980 100 200 leaves 0\nrounds 5445 100 200 leaves 12\nparse 345 100 200 leaves 4\nmessage 370 100 200 leaves 7\n"},
	} {
		if got := run(test.lib, test.main); got != test.want {
			t.Errorf("lib with %s, main with %s:\n%s\nwant:\n%s", test.lib, test.main, got, test.want)
		}
	}
}

// TestLifetimeSilent checks that the caller of a function in another package relies
// on what the function tells only if that package is compiled with releases.
func TestLifetimeSilent(t *testing.T) {
	dir := t.TempDir()
	lib := writeSource(t, "package lib\n\nfunc Or(p *int, n int) *int {\n\tif n == 0 {\n\t\treturn p\n\t}\n\treturn new(int)\n}\n")
	file := writeSource(t, "package p\n\nimport \"lib\"\n\nvar x int\n\nfunc F(n int) int { return *lib.Or(&x, n) }\n")
	importcfg := filepath.Join(dir, "importcfg")
	if err := os.WriteFile(importcfg, []byte("packagefile lib="+filepath.Join(dir, "lib.a")+"\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ setting, want string }{
		{"-d=lowerlifetime=1", "lowered: p: 0 sites released, "},
		{"-d=lowerlifetime=2", "lowered: p: 1 sites released, "},
	} {
		if out, err := compile(t, filepath.Join(dir, "lib.a"), "-p=lib", test.setting, "-pack", lib); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		out, err := compile(t, filepath.Join(dir, "p.a"), "-p=p", "-d=lowerlifetime=2,lifetime=1", "-pack", "-importcfg="+importcfg, file)
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if !strings.Contains(out, test.want) {
			t.Errorf("package lib with %s:\n%s\nwant %q", test.setting, out, test.want)
		}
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

// The function system behaves like a system call. It may copy a pointer from one
// operand to another. The functions Keep and keep of mid have no body there, and
// nothing in mid says that they are written in Go.

const numbersLib = `package lib

import "unsafe"

type Point struct{ X, Y int }

var last *Point

//go:linkname keep mid.Keep
func keep(a uintptr) { last = (*Point)(unsafe.Pointer(a)) }

//go:linkname keepToo mid.keep
func keepToo(a uintptr) { last = (*Point)(unsafe.Pointer(a)) }

func Last() *Point { return last }
`

const numbersMiddle = `package mid

import (
	"lib"
	"unsafe"
)

func Keep(a uintptr)

func keep(a uintptr)

//go:noinline
func newPoint(n int) *lib.Point { return &lib.Point{n, n + 1} }

//go:noinline
func Inside(n int) {
	p := newPoint(n)
	keep(uintptr(unsafe.Pointer(p)))
}
`

const numbersMain = `package main

import (
	"lib"
	"mid"
	"unsafe"
)

//go:noinline
func newPoint(n int) *lib.Point { return &lib.Point{n, n + 1} }

//go:uintptrkeepalive
//go:nosplit
//go:noinline
func system(to, from uintptr) {
	*(*unsafe.Pointer)(unsafe.Pointer(to)) = *(*unsafe.Pointer)(unsafe.Pointer(from))
}

//go:noinline
func copied(n int) *lib.Point {
	var to, from [1]*lib.Point
	from[0] = newPoint(n)
	system(uintptr(unsafe.Pointer(&to)), uintptr(unsafe.Pointer(&from)))
	return to[0]
}

//go:noinline
func outside(n int) {
	p := newPoint(n)
	mid.Keep(uintptr(unsafe.Pointer(p)))
}

func show(what string, p *lib.Point) {
	other := newPoint(7)
	println(what, p.X, p.Y, other.X)
}

func main() {
	show("copied", copied(5))
	outside(5)
	show("outside", lib.Last())
	mid.Inside(5)
	show("inside", lib.Last())
}
`

// TestLifetimeNumbers checks functions that get addresses as numbers. What a system
// call does with the storage has to count. If a function without a body may be
// written in Go, the storage does not get free.
func TestLifetimeNumbers(t *testing.T) {
	run := packages(t, "lib", numbersLib, "mid", numbersMiddle, "main", numbersMain)
	const want = "copied 5 6 7\noutside 5 6 7\ninside 5 6 7\n"
	for _, setting := range []string{"-d=lowerlifetime=1", "-d=lowerlifetime=2", "-d=lowerlifetime=2 -N"} {
		if got := run(setting, setting, "-std "+setting); got != want {
			t.Errorf("with %s:\n%s\nwant:\n%s", setting, got, want)
		}
	}
}

// TestLifetimeLent checks that storage is released although its address goes to a
// function in assembly as a number, in the package of the function and in others.
func TestLifetimeLent(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		name = filepath.Join(dir, name)
		if err := os.WriteFile(name, []byte(text), 0o666); err != nil {
			t.Fatal(err)
		}
		return name
	}
	const user = `
func F(n int) uintptr {
	p := make([]byte, n)
	return SYSTEM(uintptr(unsafe.Pointer(unsafe.SliceData(p))))
}
`
	lib := write("lib.go", "package lib\n\nimport \"unsafe\"\n\nfunc System(a uintptr) uintptr\n"+strings.Replace(user, "SYSTEM", "System", 1))
	file := write("p.go", "package p\n\nimport (\n\t\"lib\"\n\t\"unsafe\"\n)\n"+strings.Replace(user, "SYSTEM", "lib.System", 1))
	importcfg := write("importcfg", "packagefile lib="+filepath.Join(dir, "lib.a")+"\n")
	symabis := write("symabis", "def lib.System ABI0\n")
	for _, test := range []struct {
		args  []string
		sites int
	}{
		{nil, 0},
		{[]string{"-symabis=" + symabis}, 1},
	} {
		for _, args := range [][]string{append(test.args, "-p=lib", lib), {"-p=p", "-importcfg=" + importcfg, file}} {
			name := strings.TrimSuffix(filepath.Base(args[len(args)-1]), ".go")
			out, err := compile(t, filepath.Join(dir, name+".a"), append([]string{"-d=lowerlifetime=2,lifetime=1", "-pack"}, args...)...)
			if err != nil {
				t.Fatalf("%v: %v\n%s", args, err, out)
			}
			if want := fmt.Sprintf("lowered: %s: %d sites released, ", name, test.sites); !strings.Contains(out, want) {
				t.Errorf("with flags %v:\n%s\nwant %q", args, out, want)
			}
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
