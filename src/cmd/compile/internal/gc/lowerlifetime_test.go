// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gc_test

import (
	"bytes"
	"fmt"
	"internal/testenv"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"cmd/compile/internal/amd64"
	"cmd/compile/internal/gc"
	"cmd/compile/internal/ssagen"
	"cmd/compile/internal/toolexec"
	"cmd/internal/goobj"
)

// TestMain runs the compiler that is linked into the test instead of the
// tests if it finds itself executed by compile, or by the go command in
// TestLowerLifetimeService.
func TestMain(m *testing.M) {
	if os.Getenv("GC_TEST_TOOLEXEC") != "" && os.Getenv("GC_TEST_COMPILE") == "" {
		if err := toolexec.Run(os.Args[1:], "GC_TEST_COMPILE"); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if os.Getenv("GC_TEST_COMPILE") != "" {
		os.Args[0] = "compile"
		gc.Main(func(arch *ssagen.ArchInfo) { amd64.Init(arch) })
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// compile runs the compiler that is linked into the test and returns what
// it prints. The object file is written to obj.
func compile(t *testing.T, obj string, args ...string) (string, error) {
	t.Helper()
	cmd := testenv.Command(t, testenv.Executable(t), append([]string{"-o", obj}, args...)...)
	cmd.Env = append(cmd.Environ(), "GC_TEST_COMPILE=1", "GOROOT="+testenv.GOROOT(t), "GOOS=linux", "GOARCH=amd64")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

const lowerLifetime = "-d=lowerlifetime=1"

const lowerLifetimeSource = `package p

var a, b *int64

func variables() { x, y := int64(1), int64(2); a, b = &x, &y }

func parameters(x, y int64) { a, b = &x, &y }

func small() *[3]int64 { return new([3]int64) }

func one(x int) int { return x + 1 }

func inline(x int) int { return one(x) }

func grow(n int) []int {
	var s []int
	for i := range n {
		s = append(s, i)
	}
	return s
}
`

func writeSource(t *testing.T, src string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "x.go")
	if err := os.WriteFile(file, []byte(src), 0o666); err != nil {
		t.Fatal(err)
	}
	return file
}

// TestLowerLifetimeCalls checks that each heap variable has an object of
// its own with the setting, and the other optimizations that it turns off.
func TestLowerLifetimeCalls(t *testing.T) {
	file := writeSource(t, lowerLifetimeSource)
	calls := func(args ...string) map[string][]string {
		out, err := compile(t, filepath.Join(t.TempDir(), "x.o"), append(args, "-p=p", "-S", file)...)
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		m := make(map[string][]string)
		var fn string
		text := regexp.MustCompile(`^p\.(\w+) STEXT`)
		call := regexp.MustCompile(`\tCALL\t(\S+)\(SB\)`)
		for line := range strings.Lines(out) {
			if s := text.FindStringSubmatch(line); s != nil {
				fn = s[1]
			} else if s := call.FindStringSubmatch(line); s != nil && !strings.Contains(s[1], "morestack") && !strings.Contains(s[1], "gcWriteBarrier") {
				m[fn] = append(m[fn], s[1])
			}
		}
		return m
	}
	const newobject = "runtime.newobject"
	with, without := calls(lowerLifetime), calls()
	for _, test := range []struct {
		fn   string
		want []string
	}{
		{"variables", []string{newobject, newobject}},
		{"parameters", []string{newobject, newobject}},
		{"small", []string{newobject}},
		{"inline", []string{"p.one"}},
		{"grow", []string{"runtime.growslice"}},
	} {
		if got := with[test.fn]; !slices.Equal(got, test.want) {
			t.Errorf("%s calls %q with the setting, want %q", test.fn, got, test.want)
		}
		// Otherwise the setting would have nothing to turn off here.
		if got := without[test.fn]; slices.Equal(got, test.want) {
			t.Errorf("%s calls %q also without the setting", test.fn, got)
		}
	}
	for _, fn := range []string{"variables", "parameters"} {
		if got := without[fn]; len(got) != 1 {
			t.Errorf("%s calls %q without the setting, want one allocation", fn, got)
		}
	}
}

// TestLowerLifetimeRuntime checks that the setting does not change the code of
// the packages of the runtime, and that they have summaries all the same.
func TestLowerLifetimeRuntime(t *testing.T) {
	// Only what is exported gets into the export data.
	file := writeSource(t, lowerLifetimeSource+"\nfunc Small() *[3]int64 { return small() }\n")
	objects := func(args ...string) (export, code []byte) {
		dir := t.TempDir()
		name := filepath.Join(dir, "x.a")
		if out, err := compile(t, name, append(args, "-linkobj="+filepath.Join(dir, "x.o"), file)...); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		export, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		code, err = os.ReadFile(filepath.Join(dir, "x.o"))
		if err != nil {
			t.Fatal(err)
		}
		// The header has a hash of the export data after the magic string.
		i := bytes.Index(code, []byte(goobj.Magic))
		if i < 0 {
			t.Fatal("no object file")
		}
		clear(code[i+len(goobj.Magic):][:len(goobj.FingerprintType{})])
		return export, code
	}
	for _, test := range []struct {
		pkg  string
		same bool
	}{{"p", false}, {"internal/byteorder", true}} {
		export, code := objects("-p=" + test.pkg)
		exportWith, codeWith := objects("-p="+test.pkg, lowerLifetime)
		if same := bytes.Equal(code, codeWith); same != test.same {
			t.Errorf("package %s: same object file is %v, want %v", test.pkg, same, test.same)
		}
		if bytes.Equal(export, exportWith) {
			t.Errorf("package %s: the setting adds nothing to the export data", test.pkg)
		}
	}
}

func TestLowerLifetimeOwnership(t *testing.T) {
	file := writeSource(t, "package p\n")
	for _, setting := range []string{lowerLifetime, "-d=lifetime=1"} {
		for _, pkg := range []string{"p", "internal/byteorder"} {
			out, err := compile(t, filepath.Join(t.TempDir(), "x.o"), "-p="+pkg, "-ownership", setting, file)
			if err == nil || !strings.Contains(out, "-d=lowerlifetime and -d=lifetime cannot be used with -ownership") {
				t.Errorf("package %s: no error for -ownership and %s: %v\n%s", pkg, setting, err, out)
			}
		}
	}
}

// runner returns a function that compiles a program in testdata with the given
// flags, links it with a runtime for the given build tags, and returns what the
// program prints.
func runner(t *testing.T, file, tags string) func(name string, args ...string) string {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("the test has a compiler for linux/amd64")
	}
	testenv.MustHaveGoBuild(t)
	dir := t.TempDir()
	list := testenv.Command(t, testenv.GoToolPath(t), "list", "-export", "-deps", "-tags="+tags, "-f", "{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}", "runtime")
	cfg, err := list.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	importcfg := filepath.Join(dir, "importcfg")
	if err := os.WriteFile(importcfg, cfg, 0o666); err != nil {
		t.Fatal(err)
	}
	return func(name string, args ...string) string {
		t.Helper()
		obj, exe := filepath.Join(dir, name+".o"), filepath.Join(dir, name+".exe")
		if out, err := compile(t, obj, append(args, "-p=main", "-importcfg="+importcfg, filepath.Join("testdata", file))...); err != nil {
			t.Fatalf("compile %v: %v\n%s", args, err, out)
		}
		link := testenv.Command(t, testenv.GoToolPath(t), "tool", "link", "-importcfg="+importcfg, "-o", exe, obj)
		if out, err := link.CombinedOutput(); err != nil {
			t.Fatalf("link: %v\n%s", err, out)
		}
		cmd := testenv.Command(t, exe)
		cmd.Env = append(cmd.Environ(), "GODEBUG=clobberfree=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("run %v: %v\n%.4000s", args, err, out)
		}
		return string(out)
	}
}

// TestLowerLifetimeRun checks that a program does the same if all its
// functions are ordered before the first of them is walked.
func TestLowerLifetimeRun(t *testing.T) {
	run := runner(t, "early.go", "")
	want := run("without")
	if !strings.HasSuffix(want, "\n3\n") {
		t.Fatalf("unexpected output:\n%s", want)
	}
	if got := run("with", lowerLifetime); got != want {
		t.Errorf("with the setting:\n%s\nwithout:\n%s", got, want)
	}
	if got := run("noopt", lowerLifetime, "-N"); got != want {
		t.Errorf("with the setting and -N:\n%s\nwithout:\n%s", got, want)
	}
}

// TestLowerLifetimeKept checks that storage that is still in use when its
// function returns is not released.
func TestLowerLifetimeKept(t *testing.T) {
	run := runner(t, "kept.go", "goownership.nogc,goownership.heap")
	want := run("without", lowerLifetime)
	const setting = "-d=lowerlifetime=2"
	if got := run("with", setting); got != want {
		t.Errorf("with releases:\n%s\nwant:\n%s", got, want)
	}
	if got := run("noopt", setting, "-N"); got != want {
		t.Errorf("with releases and -N:\n%s\nwant:\n%s", got, want)
	}
}

// TestLowerLifetimeGoroutines checks that the closure of a go statement is
// released when the goroutine ends if nothing else refers to it, and that all
// other storage that goroutines use is left alone.
func TestLowerLifetimeGoroutines(t *testing.T) {
	run := runner(t, "goroutines.go", "goownership.nogc,goownership.heap")
	some := regexp.MustCompile(`leaves [1-9]\d*\n`)
	released := regexp.MustCompile(`(?m)^(released \w+ leaves) some$`)
	normal := func(out string) string { return some.ReplaceAllString(out, "leaves some\n") }

	leaks := normal(run("without", lowerLifetime))
	if strings.Contains(leaks, "leaves 0") || !strings.Contains(leaks, "\ntotal ") {
		t.Fatalf("unexpected output without releases:\n%s", leaks)
	}
	want := released.ReplaceAllString(leaks, "$1 0")
	const setting = "-d=lowerlifetime=2"
	if got := normal(run("with", setting)); got != want {
		t.Errorf("with releases:\n%s\nwant:\n%s", got, want)
	}
	if got := normal(run("noopt", setting, "-N")); got != want {
		t.Errorf("with releases and -N:\n%s\nwant:\n%s", got, want)
	}
}

// TestLowerLifetimeZero checks that an ordinary program releases everything
// that it allocates, and does the same as without releases.
func TestLowerLifetimeZero(t *testing.T) {
	run := runner(t, "zero.go", "goownership.nogc,goownership.heap")
	leaks := run("without", lowerLifetime)
	total := leaks[strings.LastIndex(leaks, "total "):]
	total, _, _ = strings.Cut(total, " and ")
	// Otherwise zero would mean nothing.
	src, err := os.ReadFile(filepath.Join("testdata", "zero.go"))
	if err != nil {
		t.Fatal(err)
	}
	names := regexp.MustCompile(`\t\{"(\w+)", \w+\},\n`).FindAllStringSubmatch(string(src), -1)
	if len(names) == 0 {
		t.Fatal("no table of functions")
	}
	for _, m := range names {
		if !strings.Contains(leaks, m[1]+" leaves ") {
			t.Errorf("without releases, %s leaves nothing:\n%s", m[1], leaks)
		}
	}
	want := total + " and 0 objects\n"
	const setting = "-d=lowerlifetime=2"
	if got := run("with", setting); got != want {
		t.Errorf("with releases:\n%s\nwant:\n%s", got, want)
	}
	if got := run("noopt", setting, "-N"); got != want {
		t.Errorf("with releases and -N:\n%s\nwant:\n%s", got, want)
	}
}
