// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const relayLibrary = `package leaf
type Page [2048]int
func Int(p *int) *int { return p }
//go:noinline
func Keep(p *Page) *Page { return p }
func At(n int, p *Page) *Page { return p }
func New(n int) *Page { p:=new(Page); p[0]=n; return p }
//go:noinline
func Clone(p *Page) *Page { q:=new(Page); q[0]=p[0]; return q }
`

func TestImportedPointerResultRejections(t *testing.T) {
	for _, tc := range []struct{ name, body, diagnostic string }{
		{"move", "p:=leaf.New(1); q:=leaf.Keep(p); p[0]=q[0]", "live owner"},
		{"stack return", "_=leak()", "cannot return a borrow"},
		{"bound stack borrow", "x:=2; q:=leaf.Int(&x); *q=3", "pointer binding requires a fresh owner"},
		{"bound stack field", "var o struct{pg leaf.Page}; q:=leaf.Keep(&o.pg); q[0]=3", "pointer binding requires a fresh owner"},
		{"exclusive arguments", "p:=leaf.New(2); pair(leaf.Keep(p),p)", "overlapping exclusive"},
		{"pending defer", "p:=leaf.New(2); defer use(p); q:=leaf.Keep(p); use(q)", "borrowed by defer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			src := "package main\nimport \"example.org/check/leaf\"\nfunc use(p *leaf.Page){p[0]++}\nfunc pair(p,q *leaf.Page){p[0]+=q[0]}\n"
			if tc.name == "stack return" {
				src += "func leak()*int{x:=1;return leaf.Int(&x)}\n"
			}
			write(t, dir, "main.go", src+"func main(){"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v\n%s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, tc.diagnostic) {
				t.Fatalf("want %q: %v\n%s", tc.diagnostic, err, out)
			}
		})
	}
}

func TestImportedResultRecord(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	write(t, dir, "leaf.go", "package leaf\n//go:noinline\nfunc Pick(n int,p *int,other *uint8)*int{return p}")
	write(t, dir, "use.go", "package use\nimport \"leaf\"\nfunc F(n int)int{p:=new(int);var other uint8;q:=leaf.Pick(n,p,&other);return *q}")
	write(t, dir, "cfg", "packagefile leaf=fixture.a\n")
	must(goTool, "tool", "compile", "-ownership", "-complete", "-pack", "-p", "leaf", "-o", "leaf.a", "leaf.go")
	archive, err := os.ReadFile(filepath.Join(dir, "leaf.a"))
	if err != nil {
		t.Fatal(err)
	}
	// Pin the archive format independently of the compiler. Pick has
	// three parameters. Its result aliases parameter 1.
	formal := func(index, readOnly byte) string {
		return summaryPrefix + string([]byte{3, wireFirstFormal + index, readOnly})
	}
	proof := formal(1, 0)
	if bytes.Count(archive, []byte(proof)) != 1 {
		t.Fatal("missing unique proof in exported leaf")
	}
	for _, tc := range []struct{ name, wire, diagnostic string }{
		{"valid", proof, ""},
		{"absent", "xxxx\x02\x03\x03\x00", "missing ownership summary"},
		{"unknown version", "GoOB\x7f\x03\x03\x00", "missing ownership summary"},
		{"old version", "GoOB\x01\x03\x03\x00", "missing ownership summary"},
		{"arity", summaryPrefix + "\x02\x05\x00", "invalid formal count"},
		{"no pointer", summaryPrefix + "\x03\x00\x00", "result kind does not match signature"},
		{"string capacity tag", summaryPrefix + string([]byte{3, 19, 0}), "invalid slice capacity signature"},
		{"incomplete length product", summaryPrefix + string([]byte{3, 21, 0}), "invalid length product parameters"},
		// The source ordinal precedes the optional trim count and bitmap.
		{"missing mutable bitmap", summaryPrefix + string([]byte{3, 22, 0}), "invalid bitmap length"},
		{"missing projection trim", summaryPrefix + string([]byte{3, 15, 0}), "invalid slice view trim"},
		{"missing mutable trim", summaryPrefix + string([]byte{3, 23, 0}), "invalid slice view trim"},
		{"truncated projection source", summaryPrefix + string([]byte{3, 15, 128}), "invalid view source"},
		{"truncated mutable source", summaryPrefix + string([]byte{3, 23, 128}), "invalid view source"},
		{"static row with pointer inputs", summaryPrefix + string([]byte{3, 25, 0}), "result kind does not match signature"},
		{"previous formal numbering", "GoOB" + string([]byte{143, 3, 26, 0}), "missing ownership summary"},
		{"element without slice", summaryPrefix + string([]byte{3, wireElementResult, 0}), "result kind does not match signature"},
		{"missing string bound", summaryPrefix + string([]byte{3, wireBoundedStringResult, 0}), "invalid string byte limit"},
		{"missing text bitmap", summaryPrefix + string([]byte{3, wireTextErrorResult, 0}), "invalid bitmap length"},
		{"missing text source", summaryPrefix + string([]byte{3, wireTextErrorResult, 8}), "invalid string view source"},
		{"scalar formal", formal(0, 0), "invalid returned formal"},
		{"wrong pointer type", formal(2, 0), "invalid returned formal"},
		{"past last formal", formal(3, 0), "invalid result ordinal"},
		{"returned formal marked read-only", formal(1, 2), "invalid returned formal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "fixture.a", string(bytes.Replace(archive, []byte(proof), []byte(tc.wire), 1)))
			out, err := run(goTool, "tool", "compile", "-complete", "-ownership", "-p", "use", "-importcfg", "cfg", "-o", "use.a", "use.go")
			if (err == nil) != (tc.diagnostic == "") || !strings.Contains(out, tc.diagnostic) {
				t.Fatalf("want %q: %v\n%s", tc.diagnostic, err, out)
			}
		})
	}
}

// Both implementations have the same public signature and stay out of line.
// Changing who owns the result invalidates the old caller and intermediate,
// including a copy of the leaf declaration forwarded in a generic body.
func TestStaleResultOrigin(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	cfg := must(goTool, "list", "-export", "-deps", "-tags=goownership", "-f", "{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}", "runtime")
	write(t, dir, "cfg", cfg+"packagefile example/leaf=leaf.a\npackagefile example/mid=mid.a\n")
	compile := func(pkg, out, file string) {
		must(goTool, "tool", "compile", "-d=syncframes=0", "-ownership", "-complete", "-pack", "-p", pkg, "-importcfg", "cfg", "-o", out, file)
	}
	leaf := func(body string) {
		write(t, dir, "leaf.go", "package leaf\n//go:noinline\nfunc Result(p *int)*int{"+body+"}")
		compile("example/leaf", "leaf.a", "leaf.go")
	}
	leaf("q:=new(int);*q=*p;return q")
	write(t, dir, "mid.go", "package mid\nimport \"example/leaf\"\nfunc Read[T ~int](p *int,n T)int{own:=new(int);*own=*p;q:=leaf.Result(own);return *q+int(n)}")
	compile("example/mid", "mid.a", "mid.go")
	main := func(imports string) {
		write(t, dir, "main.go", "package main\nimport ("+imports+")\nfunc main(){v:=2;q:=leaf.Result(&v);if *q==2 && mid.Read(&v,3)==5{println(\"pass\")}}")
	}
	main("\"example/leaf\"; \"example/mid\"")
	compile("main", "main.a", "main.go")
	link := []string{"tool", "link", "-importcfg", "cfg", "-o", "app", "main.a"}
	must(goTool, link...)
	if out := must(filepath.Join(dir, "app")); out != "pass\n" {
		t.Fatal(out)
	}
	leaf("return p")
	if out, err := run(goTool, link...); err == nil || !strings.Contains(out, "fingerprint mismatch") {
		t.Fatalf("stale caller: %v\n%s", err, out)
	}
	// Keep main's own use valid with either contract. The generic body was
	// compiled against the previous leaf and still carries its fingerprint.
	for _, imports := range []string{"\"example/leaf\"; \"example/mid\"", "\"example/mid\"; \"example/leaf\""} {
		write(t, dir, "main.go", "package main\nimport ("+imports+")\nfunc main(){p:=new(int);q:=leaf.Result(p);if mid.Read(q,0)==0{println(\"pass\")}}")
		out, err := run(goTool, "tool", "compile", "-d=syncframes=0", "-ownership", "-complete", "-pack", "-p", "main", "-importcfg", "cfg", "-o", "main.a", "main.go")
		if err == nil {
			out, err = run(goTool, link...)
		}
		if err == nil || !strings.Contains(out, "fingerprint mismatch") {
			t.Fatalf("stale intermediate: %v\n%s", err, out)
		}
	}
}

// A checked caller requires a body proof for scalar calls and a borrow
// contract for pointer arguments, even when no pointer is returned.
func TestUncertifiedBorrowCall(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	write(t, dir, "leaf.go", "package leaf\nvar retained *int\nfunc Stash(p *int){retained=p}\nfunc Inc(n int)int{return n+1}\ntype Cell int\nfunc (p *Cell) Stash(){retained=(*int)(p)}")
	must(goTool, "tool", "compile", "-complete", "-pack", "-p", "leaf", "-o", "leaf.a", "leaf.go")
	write(t, dir, "cfg", "packagefile leaf=leaf.a\n")
	args := []string{"tool", "compile", "-ownership", "-complete", "-p", "use", "-importcfg", "cfg", "-o", "use.a", "use.go"}
	write(t, dir, "use.go", "package use\nimport \"leaf\"\nfunc F(n int)int{return leaf.Inc(n)}")
	must(goTool, "tool", "compile", "-complete", "-p", "use", "-importcfg", "cfg", "-o", "ordinary.a", "use.go")
	if out, err := run(goTool, args...); err == nil || !strings.Contains(out, "missing ownership summary for Inc") {
		t.Fatalf("uncertified scalar call: %v\n%s", err, out)
	}
	write(t, dir, "use.go", "package use\nimport \"leaf\"\nfunc F(n int){leaf.Stash(&n)}")
	if out, err := run(goTool, args...); err == nil || !strings.Contains(out, "missing ownership summary for Stash") {
		t.Fatalf("uncertified call: %v\n%s", err, out)
	}
	write(t, dir, "use.go", "package use\nimport \"leaf\"\nfunc F(){var n leaf.Cell; n.Stash()}")
	if out, err := run(goTool, args...); err == nil || !strings.Contains(out, "missing ownership summary for (*Cell).Stash") {
		t.Fatalf("uncertified pointer method: %v\n%s", err, out)
	}
}

// Ordinary and checked instantiations may generate different allocation
// code for the same dupok text symbol. Even when the caller uses only
// scalar entry points, the explicit imports must form a checked graph.
func TestMixedGenericResultOrigins(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	cfg := must(goTool, "list", "-export", "-deps", "-tags=goownership", "-f", "{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}", "runtime")
	write(t, dir, "cfg", cfg+"packagefile example/leaf=leaf.a\npackagefile example/checked=checked.a\npackagefile example/ordinary=ordinary.a\n")
	write(t, dir, "leaf.go", "package leaf\n//go:noinline\nfunc New[T ~int](n T)*int{p:=new(int);*p=int(n);return p}")
	must(goTool, "tool", "compile", "-ownership", "-complete", "-pack", "-p", "example/leaf", "-o", "leaf.a", "leaf.go")
	for _, pkg := range []string{"ordinary", "checked"} {
		write(t, dir, pkg+".go", "package "+pkg+"\nimport \"example/leaf\"\n//go:noinline\nfunc V(n int)int{p:=leaf.New(n);return *p}")
		args := []string{"tool", "compile", "-complete", "-pack", "-l", "-p", "example/" + pkg, "-importcfg", "cfg", "-o", pkg + ".a"}
		if pkg == "checked" {
			args = append(args, "-ownership")
		}
		must(goTool, append(args, pkg+".go")...)
		if out := must(goTool, "tool", "nm", pkg+".a"); !strings.Contains(out, " T example/leaf.New[go.shape.int]") {
			t.Fatalf("%s did not emit the duplicate generic text:\n%s", pkg, out)
		}
	}
	for _, imports := range []string{"\"example/ordinary\"; \"example/checked\"", "\"example/checked\"; \"example/ordinary\""} {
		write(t, dir, "main.go", "package main\nimport ("+imports+")\nfunc main(){if ordinary.V(3)+checked.V(4)==7{println(\"pass\")}}")
		args := []string{"tool", "compile", "-complete", "-ownership", "-pack", "-p", "main", "-importcfg", "cfg", "-o", "main.a", "main.go"}
		if out, err := run(goTool, args...); err == nil || !strings.Contains(out, "missing ownership summary for V") {
			t.Fatalf("unchecked scalar entry point: %v\n%s", err, out)
		}
		// A blank import has no call to check. Both copies of New still
		// reach the linker, which must reject either import order.
		blank := strings.Replace(imports, "\"example/ordinary\"", "_ \"example/ordinary\"", 1)
		write(t, dir, "main.go", "package main\nimport ("+blank+")\nfunc main(){if checked.V(4)==4{println(\"pass\")}}")
		must(goTool, args...)
		if out, err := run(goTool, "tool", "link", "-importcfg", "cfg", "-o", "mixed", "main.a"); err == nil || !strings.Contains(out, "requires checked import example/ordinary") {
			t.Fatalf("mixed dupok definitions with %s: %v\n%s", imports, err, out)
		}
	}
}

// Neither the signature nor any inline body changes. Both write effects
// and the receiver field set must invalidate an earlier caller.
func TestStaleMethodEffects(t *testing.T) {
	t.Run("write", func(t *testing.T) {
		checkStaleEffect(t,
			"type N int\n//go:noinline\nfunc(p *N) Sum(q *N)N{return *p+*q}",
			"type N int\n//go:noinline\nfunc(p *N) Sum(q *N)N{*p=1;return *p+*q}",
			"n:=leaf.N(3);if n.Sum(&n)==6", "overlapping exclusive")
	})
	t.Run("fields", func(t *testing.T) {
		const prefix = "type N struct{ X,Y int }\n//go:noinline\nfunc(p *N) Sum(q *int)int{"
		checkStaleEffect(t, prefix+"p.X++;return *q}", prefix+"p.Y++;return *q}",
			"var n leaf.N;if n.Sum(&n.Y)==0", "overlapping exclusive")
	})
}

func TestStaleStringBorrow(t *testing.T) {
	const prefix = "//go:noinline\nfunc Read(s string)string{"
	checkStaleEffect(t, prefix+`if len(s)==2{return "ok"};return ""}`, prefix+`return s}`,
		`x:="x";s:=x+x;var v string;v=leaf.Read(s);if v=="ok"`, "owned string cannot")
}

func checkStaleEffect(t *testing.T, before, after, use, diagnostic string) {
	t.Helper()
	checkStaleSelection(t, "", before, after, use, diagnostic)
}

func checkStaleSelection(t *testing.T, roots, before, after, use, diagnostic string) {
	t.Helper()
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	cfg := must(goTool, "list", "-export", "-deps", "-tags=goownership", "-f", "{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}", "runtime")
	write(t, dir, "cfg", cfg+"packagefile example/leaf=leaf.a\n")
	args := func(pkg, file string) []string {
		config := "cfg"
		if pkg == "example/leaf" && roots != "" {
			config = "roots"
			write(t, dir, config, cfg+"ownershiproots "+roots+"\n")
		}
		return []string{"tool", "compile", "-d=syncframes=0", "-l", "-ownership", "-complete", "-pack", "-p", pkg, "-importcfg", config, "-o", file + ".a", file + ".go"}
	}
	leaf := func(body string) {
		write(t, dir, "leaf.go", "package leaf\n"+body)
		must(goTool, args("example/leaf", "leaf")...)
	}
	leaf(before)
	write(t, dir, "main.go", `package main
import "example/leaf"
func main(){`+use+`{println("ok")}}`)
	caller := args("main", "main")
	must(goTool, caller...)
	link := []string{"tool", "link", "-importcfg", "cfg", "-o", "app", "main.a"}
	must(goTool, link...)
	if out := must(filepath.Join(dir, "app")); out != "ok\n" {
		t.Fatal(out)
	}
	leaf(after)
	if out, err := run(goTool, link...); err == nil || !strings.Contains(out, "fingerprint mismatch") {
		t.Fatalf("stale caller: %v %s", err, out)
	}
	// Alias and effect checks run at compile time. A residual bounds
	// panic can be rejected only after the final SSA optimizations.
	out, err := run(goTool, caller...)
	if err == nil {
		out, err = run(goTool, link...)
	}
	if err == nil || !strings.Contains(out, diagnostic) {
		t.Fatalf("fresh caller: %v %s", err, out)
	}
}

func TestImportedMutatingRelay(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Adjust(n int,p *int,q *int)*int{
	*q++
	if n<0{*p-=n;return p}
	*p+=n
	return p
}
func Value(n int)*int{p:=new(int);*p=n;return p}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	p:=leaf.Value(30)
	var calls int
	leaf.Adjust(1,p,&calls)
	_=leaf.Adjust(-2,p,&calls)
	q:=leaf.Adjust(4,p,&calls)
	q=leaf.Adjust(5,q,&calls)
	if *q==42 && calls==4 {println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestImportedMutatingRelayReject(t *testing.T) {
	for _, tc := range []struct{ name, body, use string }{
		{"moved owner", "*p++;return p", "r:=leaf.F(p,q);_=*r;_=*p"},
		{"alias", "*p++;return p", "leaf.F(p,p)"},
		{"mixed results", "if *p<0{return q};*p++;return p", "leaf.F(p,q)"},
		{"replacement", "*p++;p=q;return p", "leaf.F(p,q)"},
		{"new object", "if *p<0{return new(int)};return p", "leaf.F(p,q)"},
		{"address taken", "pp:=&p;*pp=q;return p", "leaf.F(p,q)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", "package leaf\nfunc F(p,q *int)*int{"+tc.body+"}")
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\nfunc main(){p,q:=new(int),new(int);_=*q;"+tc.use+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, args := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, args...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected rejection %v: %v %s", args, err, out)
				}
			}
		})
	}
}

// The return type is unchanged when a getter selects a different int.
// Its caller may have proved a live borrow of the other field, so
// the two versions must not link interchangeably.
func TestStaleFieldResult(t *testing.T) {
	const pair = `type Pair struct{ Tag byte; Left, Right int }
//go:noinline
`
	t.Run("direct", func(t *testing.T) {
		checkFieldChange(t, pair+"func Pick(p *Pair)*int{return &p.")
	})
	t.Run("forwarded", func(t *testing.T) {
		checkFieldChange(t, pair+`func Pick(p *Pair)*int{return pick(p)}
//go:noinline
func pick(p *Pair)*int{return &p.`)
	})
	t.Run("local", func(t *testing.T) {
		checkFieldChange(t, pair+`func Pick(p *Pair)*int{q:=pick(p);return q}
//go:noinline
func pick(p *Pair)*int{return &p.`)
	})
	t.Run("nested", func(t *testing.T) {
		checkFieldChange(t, `type Fields struct{ Left, Right int }
type Pair struct{ Tag byte; Fields }
//go:noinline
func Pick(p *Pair)*int{return pick(fields(p))}
//go:noinline
func fields(p *Pair)*Fields{return &p.Fields}
//go:noinline
func pick(p *Fields)*int{return &p.`)
	})
	t.Run("generic", func(t *testing.T) {
		checkFieldChange(t, `type pair[T any] struct{ Tag byte; Left, Right T }
type Pair = pair[int]
//go:noinline
func Pick(p *Pair)*int{return pick(p)}
//go:noinline
func pick[T any](p *pair[T])*T{return &p.`)
	})
}

func checkFieldChange(t *testing.T, prefix string) {
	t.Helper()
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	cfg := must(goTool, "list", "-export", "-deps", "-tags=goownership", "-f", "{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}", "runtime")
	write(t, dir, "cfg", cfg+"packagefile example/leaf=leaf.a\n")
	compile := func(pkg, out, file string) {
		must(goTool, "tool", "compile", "-d=syncframes=0", "-ownership", "-complete", "-pack", "-p", pkg, "-importcfg", "cfg", "-o", out, file)
	}
	leaf := func(field string) {
		write(t, dir, "leaf.go", "package leaf\n"+prefix+field+"}")
		compile("example/leaf", "leaf.a", "leaf.go")
	}
	leaf("Left")
	write(t, dir, "main.go", `package main
import "example/leaf"
func main(){
 p:=new(leaf.Pair)
 q:=leaf.Pick(p)
 p.Right=2
 *q=40
 if *q+p.Right==42{println("pass")}
}`)
	compile("main", "main.a", "main.go")
	link := []string{"tool", "link", "-importcfg", "cfg", "-o", "app", "main.a"}
	must(goTool, link...)
	if out := must(filepath.Join(dir, "app")); out != "pass\n" {
		t.Fatal(out)
	}
	leaf("Right")
	if out, err := run(goTool, link...); err == nil || !strings.Contains(out, "fingerprint mismatch") {
		t.Fatalf("changed field linked against the old proof: %v\n%s", err, out)
	}
	out, err := run(goTool, "tool", "compile", "-ownership", "-complete", "-p", "main", "-importcfg", "cfg", "-o", "main.a", "main.go")
	if err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
		t.Fatalf("expected the newly conflicting write to fail: %v\n%s", err, out)
	}
}
