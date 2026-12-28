// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime_test

import (
	"bytes"
	"fmt"
	"internal/testenv"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"cmd/compile/internal/amd64"
	"cmd/compile/internal/gc"
	"cmd/compile/internal/lifetime"
	"cmd/compile/internal/ssagen"
	"cmd/compile/internal/toolexec"
)

// TestMain runs the compiler that is linked into the test instead of the
// tests if it finds itself executed by lifetime.Compile, or by the go command
// in TestCompiled.
func TestMain(m *testing.M) {
	if os.Getenv("LIFETIME_TEST_TOOLEXEC") != "" && os.Getenv("LIFETIME_TEST_COMPILE") == "" {
		if err := toolexec.Run(os.Args[1:], "LIFETIME_TEST_COMPILE"); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if os.Getenv("LIFETIME_TEST_COMPILE") != "" {
		os.Args[0] = "compile"
		gc.Main(func(arch *ssagen.ArchInfo) { amd64.Init(arch) })
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// TestOwners checks the reports on the files in testdata. The want comment
// of a line has a regular expression for each report on it.
func TestOwners(t *testing.T) {
	importcfg := lifetime.ImportDep(t)
	for _, name := range []string{"owners.go", "imported.go", "address.go"} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join("testdata", name)
			out, _ := lifetime.Compile(t, "-p=x", importcfg, "-d=lifetime=2", file)
			checkReports(t, file, string(out))
		})
	}
	t.Run("system.go", func(t *testing.T) {
		// Only the standard library has functions that behave like system calls.
		file, symabis := filepath.Join("testdata", "system.go"), filepath.Join(t.TempDir(), "symabis")
		if err := os.WriteFile(symabis, []byte("def x.assembled ABI0\ndef x.assembledPointer ABI0\ndef x.assembledStore ABI0\n"), 0o666); err != nil {
			t.Fatal(err)
		}
		out, _ := lifetime.Compile(t, "-p=x", "-std", "-symabis="+symabis, "-d=lifetime=2", file)
		checkReports(t, file, string(out))
	})
}

// TestLeftOut checks that functions in which nothing can be released, or that
// would take too long, are left out as a whole.
func TestLeftOut(t *testing.T) {
	var list strings.Builder
	list.WriteString("func f() {\n\tvar x *T\n")
	for range 12000 {
		// Each call makes the whole list shared again.
		list.WriteString("\tx = &T{x}\n\tuse(x)\n")
	}
	list.WriteString("}\n")
	// The array is too large for the frame.
	const usual = "func f() {\n\tx := new([1 << 15]T)\n\tread(&x[1])\n}\n"
	// The map is in the frame, but its tables are not.
	const table = "func f(n int) int {\n\tm := make(map[int]int, n)\n\tm[n] = n\n\treturn len(m)\n}\n"
	for _, test := range []struct{ name, src, want string }{
		{"usual", usual, "lowered: x: 1 sites released, 0 passed on, 0 left out"},
		{"map", table, "lowered: x: 1 sites released, 0 passed on, 0 left out"},
		{"map nosplit", "//go:nosplit\n" + table, "left out: 1 function with go:nosplit or go:norace"},
		{"nosplit", "//go:nosplit\n" + usual, "left out: 1 function with go:nosplit or go:norace"},
		{"norace", "//go:norace\n" + usual, "left out: 1 function with go:nosplit or go:norace"},
		{"cgo", "//go:cgo_unsafe_args\n" + usual, "not analyzed: results that are set through the address of a parameter"},
		{"range", "func f(seq func(func() bool)) {\n\tx := &T{}\n\tread(x)\n\tfor range seq {\n\t\tdefer read(nil)\n\t}\n}\n",
			"not analyzed: range over a function whose body has a defer statement"},
		{"large", list.String(), "not analyzed: too large"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.name == "large" && testing.Short() {
				t.Skip("takes several seconds")
			}
			file := filepath.Join(t.TempDir(), "x.go")
			src := "package x\n\ntype T struct{ next *T }\n\nvar use func(*T)\n\nvar sink T\n\n//go:noinline\nfunc read(x *T) {\n\tif x != nil && x.next == &sink {\n\t\tprintln()\n\t}\n}\n\n" + test.src
			if err := os.WriteFile(file, []byte(src), 0o666); err != nil {
				t.Fatal(err)
			}
			out, _ := lifetime.Compile(t, "-p=x", "-std", "-d=lowerlifetime=2,lifetime=2", file)
			if !strings.Contains(string(out), test.want) {
				t.Errorf("the output does not have %q:\n%.2000s", test.want, out)
			}
		})
	}
}

func checkReports(t *testing.T, file, out string) {
	src, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	wants := make(map[int][]*regexp.Regexp)
	quoted := regexp.MustCompile(`"[^"]*"`)
	for i, line := range strings.Split(string(src), "\n") {
		if _, want, ok := strings.Cut(line, "// want "); ok {
			for _, s := range quoted.FindAllString(want, -1) {
				wants[i+1] = append(wants[i+1], regexp.MustCompile(s[1:len(s)-1]))
			}
		}
	}
	line := regexp.MustCompile(regexp.QuoteMeta(filepath.Base(file)) + `:(\d+):\d+: lifetime: (.*)`)
	for _, m := range line.FindAllStringSubmatch(out, -1) {
		n, _ := strconv.Atoi(m[1])
		i := slices.IndexFunc(wants[n], func(want *regexp.Regexp) bool { return want.MatchString(m[2]) })
		if i < 0 {
			t.Errorf("line %d: unexpected report: %s", n, m[2])
			continue
		}
		wants[n] = slices.Delete(wants[n], i, i+1)
	}
	for n, list := range wants {
		for _, want := range list {
			t.Errorf("line %d: no report matches %q", n, want)
		}
	}
	if t.Failed() {
		t.Logf("%s", out)
	}
}

// stdPackages are the packages of the standard library to analyze.
var stdPackages = []string{"bufio", "bytes", "strings", "container/list", "context", "encoding/json", "net/textproto", "net/http"}

// stdArgs returns the compiler arguments for each of stdPackages, as the go
// command would choose them.
func stdArgs(t *testing.T) map[string][]string {
	t.Helper()
	if testing.Short() {
		t.Skip("compiles large packages")
	}
	testenv.MustHaveGoBuild(t)
	const format = `{{.ImportPath}}|{{.Export}}|{{.Dir}}|{{join .GoFiles " "}}|{{range $k, $v := .ImportMap}}importmap {{$k}}={{$v}} {{end}}`
	cmd := testenv.Command(t, testenv.GoToolPath(t), append([]string{"list", "-export", "-deps", "-f", format}, stdPackages...)...)
	cmd.Env = append(cmd.Environ(), "GOOS=linux", "GOARCH=amd64")
	list, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	var exports strings.Builder
	files := make(map[string][]string)
	for line := range strings.Lines(string(list)) {
		f := strings.Split(strings.TrimSpace(line), "|")
		if f[1] != "" {
			fmt.Fprintf(&exports, "packagefile %s=%s\n", f[0], f[1])
		}
		for _, name := range strings.Fields(f[3]) {
			files[f[0]] = append(files[f[0]], filepath.Join(f[2], name))
		}
		if f[4] != "" {
			exports.WriteString(strings.ReplaceAll(f[4], " importmap ", "\nimportmap ") + "\n")
		}
	}
	cfg := filepath.Join(t.TempDir(), "importcfg")
	if err := os.WriteFile(cfg, []byte(exports.String()), 0o666); err != nil {
		t.Fatal(err)
	}
	args := make(map[string][]string)
	for _, pkg := range stdPackages {
		args[pkg] = append([]string{"-p=" + pkg, "-std", "-importcfg=" + cfg}, files[pkg]...)
	}
	return args
}

// TestVariables checks that the analysis considers every variable that the
// compiler moves to the heap, and that it takes no other for one of them.
func TestVariables(t *testing.T) {
	check := func(t *testing.T, args ...string) {
		// Without inlining, each variable has one position.
		out, _ := lifetime.Compile(t, append([]string{"-m", "-d=lifetime=2"}, args...)...)
		reported := make(map[string]string)
		for _, m := range regexp.MustCompile(`(?m)^(.*): lifetime: variable: (.*)$`).FindAllStringSubmatch(string(out), -1) {
			reported[m[1]] = m[2]
		}
		moved := regexp.MustCompile(`(?m)^(.*): moved to heap: (.*)$`).FindAllStringSubmatch(string(out), -1)
		inHeap := make(map[string]bool)
		for _, m := range moved {
			inHeap[m[1]] = true
			if reported[m[1]] == "" {
				t.Errorf("%s: no report for variable %s", m[1], m[2])
			}
		}
		for pos, r := range reported {
			if inFrame := strings.HasSuffix(r, "; in the frame"); inFrame == inHeap[pos] {
				t.Errorf("%s: moved to heap: %v, but the report is: %s", pos, inHeap[pos], r)
			}
		}
		t.Logf("%d of %d variables move to the heap", len(moved), len(reported))
	}
	t.Run("owners", func(t *testing.T) { check(t, "-p=x", filepath.Join("testdata", "owners.go")) })
	for pkg, args := range stdArgs(t) {
		t.Run(pkg, func(t *testing.T) { check(t, args...) })
	}
}

// TestConversions checks that the compiler makes a copy for every conversion
// between string and []byte that the analysis reports: there has to be a call
// that does it. A copy of the constant "" is an object without a size, which
// the compiler does not need a call for.
func TestConversions(t *testing.T) {
	report := regexp.MustCompile(`(?m)^(.*?):(\d+):\d+: lifetime: string or byte conversion: (.*)$`)
	call := regexp.MustCompile(`(?m)\((.*?):(\d+)\)\t(?:CALL\truntime\.(?:slicebytetostring|stringtoslicebyte|concatstring.*|concatbyte.*|intstring|slicerunetostring|stringtoslicerune)|LEAQ\truntime\.zerobase)\(SB\)`)
	check := func(t *testing.T, args ...string) {
		// Without inlining, a call is on the line of its conversion.
		out, _ := lifetime.Compile(t, append([]string{"-S", "-d=lifetime=2"}, args...)...)
		calls := make(map[string]int)
		for _, m := range call.FindAllStringSubmatch(string(out), -1) {
			calls[m[1]+":"+m[2]]++
		}
		copies := make(map[string]int)
		for _, m := range report.FindAllStringSubmatch(string(out), -1) {
			copies[m[1]+":"+m[2]]++
		}
		for pos, n := range copies {
			if calls[pos] < n {
				t.Errorf("%s: %d conversions are said to make a copy, but there are %d calls", pos, n, calls[pos])
			}
		}
		t.Logf("%d lines have conversions that make a copy", len(copies))
	}
	t.Run("owners", func(t *testing.T) { check(t, "-p=x", filepath.Join("testdata", "owners.go")) })
	for pkg, args := range stdArgs(t) {
		t.Run(pkg, func(t *testing.T) { check(t, args...) })
	}
}

// TestStd analyzes packages of the standard library. It checks that all
// functions are analyzed, and that this does not change the program. The
// report itself is in the log.
func TestStd(t *testing.T) {
	counts := regexp.MustCompile(`(\d+) functions: (\d+) analyzed, (\d+) not analyzed, (\d+) without a body`)
	args := stdArgs(t)
	for _, pkg := range stdPackages {
		t.Run(pkg, func(t *testing.T) {
			_, off := lifetime.Compile(t, append([]string{"-d=lowerlifetime=1"}, args[pkg]...)...)
			out, on := lifetime.Compile(t, append([]string{"-d=lifetime=1"}, args[pkg]...)...)
			if !bytes.Equal(on, off) {
				t.Errorf("the object file changes with the setting: %d and %d bytes", len(off), len(on))
			}
			m := counts.FindStringSubmatch(string(out))
			if m == nil {
				t.Fatalf("no count of functions:\n%s", out)
			}
			var n [4]int
			for i := range n {
				n[i], _ = strconv.Atoi(m[i+1])
			}
			if n[0] == 0 || n[0] != n[1]+n[2]+n[3] {
				t.Errorf("not all functions are accounted for: %s", m[0])
			}
			if n[2] != 0 {
				t.Errorf("%d functions are not analyzed", n[2])
			}
			if strings.Contains(string(out), "missing from the graph") {
				t.Error("allocations are missing from the graph")
			}
			t.Logf("%s", out)
		})
	}
}
