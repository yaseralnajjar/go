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

// TestLifetimeSummaries checks that a program in two packages, whose calls
// between them hand over storage, releases everything if the export data says
// who is responsible, and not otherwise. It also checks that a compiler without
// the setting can read such export data.
func TestLifetimeSummaries(t *testing.T) {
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
	lib, rest := splitZero(t)
	libFile, mainFile := write("lib.go", lib), write("main.go", rest)
	list, err := testenv.Command(t, testenv.GoToolPath(t), "list", "-export", "-deps", "-tags=goownership.nogc,goownership.heap",
		"-f", "{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}", "runtime").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	libObj, mainObj, exe := filepath.Join(dir, "lib.a"), filepath.Join(dir, "main.o"), filepath.Join(dir, "main.exe")
	importcfg := write("importcfg", string(list)+"\npackagefile lib="+libObj+"\n")
	run := func(libSetting, mainSetting string) string {
		t.Helper()
		if out, err := compile(t, libObj, "-p=lib", libSetting, "-pack", libFile); err != nil {
			t.Fatalf("compile lib with %s: %v\n%s", libSetting, err, out)
		}
		if out, err := compile(t, mainObj, "-p=main", mainSetting, "-importcfg="+importcfg, mainFile); err != nil {
			t.Fatalf("compile main with %s: %v\n%s", mainSetting, err, out)
		}
		link := testenv.Command(t, testenv.GoToolPath(t), "tool", "link", "-importcfg="+importcfg, "-o", exe, mainObj)
		if out, err := link.CombinedOutput(); err != nil {
			t.Fatalf("link: %v\n%s", err, out)
		}
		cmd := testenv.Command(t, exe)
		cmd.Env = append(cmd.Environ(), "GODEBUG=clobberfree=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("run with %s and %s: %v\n%.4000s", libSetting, mainSetting, err, out)
		}
		return string(out)
	}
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
