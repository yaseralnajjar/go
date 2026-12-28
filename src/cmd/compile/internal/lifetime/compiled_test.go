// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"fmt"
	"internal/testenv"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

var driverFile = filepath.Join("testdata", "driver", "driver.go")

// TestCompiled compares the interpreter with compiled code: the results of
// a function, whether it panics, and the state of memory afterwards. This
// covers the order of evaluation where the language leaves it open. The
// interpreter executes the program as Lower orders it, so the test shows that
// this has the same effect as the ordinary order, and TestDifferential that
// the graphs have it, too.
func TestCompiled(t *testing.T) {
	testenv.MustHaveGoRun(t)
	fns := load(t)

	const runsPerFunc = 12
	var input strings.Builder
	var want []string
	generic, dynamic := 0, 0
	for _, fn := range randomFunctions(fns)[:min(len(randomFunctions(fns)), 1500)] {
		for i := range runsPerFunc {
			if r := interpret(fn, int64(i)); r != nil && !r.unordered {
				call := fmt.Sprintf("%s %d", fn.Sym().Name, i)
				fmt.Fprintf(&input, "%s x%s\n", call, r.tosses)
				want = append(want, call+" "+r.outcome)
				generic += bool2int(r.generic)
				dynamic += bool2int(r.dynamic)
			}
		}
	}

	dir := t.TempDir()
	forms, err := os.ReadFile(formsFile)
	if err != nil {
		t.Fatal(err)
	}
	driver, err := os.ReadFile(driverFile)
	if err != nil {
		t.Fatal(err)
	}
	var table strings.Builder
	table.WriteString("package main\n\nvar functions = map[string]any{\n")
	for _, fn := range randomFunctions(fns) {
		fmt.Fprintf(&table, "\t%q: %s,\n", fn.Sym().Name, fn.Sym().Name)
	}
	table.WriteString("}\n")
	var files []string
	for name, text := range map[string]string{
		"random.go": compiledProgram(randomProgram(*randomSeed, *randomFuncs)),
		"forms.go":  compiledProgram(string(forms)),
		"dep.go":    depSource(t, "main"),
		"driver.go": string(driver),
		"table.go":  table.String(),
	} {
		name = filepath.Join(dir, name)
		if err := os.WriteFile(name, []byte(text), 0o666); err != nil {
			t.Fatal(err)
		}
		files = append(files, name)
	}
	compare := func(t *testing.T, exe string) {
		cmd := testenv.Command(t, exe)
		cmd.Env = append(cmd.Environ(), "GODEBUG=clobberfree=1")
		cmd.Stdin = strings.NewReader(input.String())
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v\n%s", err, stderr.String()[:min(stderr.Len(), 4000)])
		}
		got := strings.Split(strings.TrimSpace(string(out)), "\n")
		if len(got) != len(want) {
			t.Fatalf("%d results of %d calls", len(got), len(want))
		}
		bad := 0
		last := ""
		for i := range got {
			if got[i] == want[i] {
				continue
			}
			name, _, _ := strings.Cut(want[i], " ")
			if name == last {
				continue
			}
			last = name
			if bad++; bad <= 5 {
				fn := fns[slices.IndexFunc(fns, func(fn *ir.Func) bool { return fn.Sym().Name == name })]
				t.Errorf("interpreter: %s\ncompiled:    %s\n%s", want[i], got[i], source(fn))
			}
		}
		if bad > 5 {
			t.Errorf("%d functions differ", bad)
		}
	}
	// The ordinary compiler shares no part of the owner mode of package walk
	// with the interpreter.
	t.Run("ordinary", func(t *testing.T) {
		exe := filepath.Join(dir, "ordinary.exe")
		cmd := testenv.Command(t, testenv.GoToolPath(t), append([]string{"build", "-o", exe}, files...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		compare(t, exe)
	})
	// With releases, the runtime reports a release of something that is not
	// allocated, and overwrites what is released.
	for _, test := range []struct{ name, tags, setting string }{
		{"lowered", "", "-d=lowerlifetime=1"},
		{"released", "goownership.nogc,goownership.heap", "-d=lowerlifetime=2,lifetime=1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
				t.Skip("the test has a compiler for linux/amd64")
			}
			list := testenv.Command(t, testenv.GoToolPath(t), "list", "-export", "-deps", "-tags="+test.tags, "-f", "{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}",
				"bufio", "fmt", "math/rand", "os", "reflect", "slices", "strings")
			cfg, err := list.Output()
			if err != nil {
				t.Fatalf("go list: %v", err)
			}
			importcfg, object, exe := filepath.Join(dir, "importcfg"), filepath.Join(dir, "lowered.o"), filepath.Join(dir, "lowered.exe")
			if err := os.WriteFile(importcfg, cfg, 0o666); err != nil {
				t.Fatal(err)
			}
			out, obj := Compile(t, append([]string{"-p=main", test.setting, "-importcfg=" + importcfg}, files...)...)
			for line := range strings.Lines(string(out)) {
				if strings.HasPrefix(line, "lowered: ") {
					t.Log(strings.TrimSpace(line))
				}
			}
			if err := os.WriteFile(object, obj, 0o666); err != nil {
				t.Fatal(err)
			}
			link := testenv.Command(t, testenv.GoToolPath(t), "tool", "link", "-importcfg="+importcfg, "-o", exe, object)
			if out, err := link.CombinedOutput(); err != nil {
				t.Fatalf("link: %v\n%s", err, out)
			}
			compare(t, exe)
		})
	}
	// Code that counts claims (see ssa/claims.go) does not depend on the graphs
	// of this package. All packages of a program have to be compiled for it.
	for _, test := range []struct{ name, setting string }{
		{"claims", "-d=ownclaims=1"},
		{"every claim", "-d=ownclaims=2"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if testing.Short() {
				t.Skip("compiles the standard library")
			}
			if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
				t.Skip("the test has a compiler for linux/amd64")
			}
			exe := filepath.Join(dir, "claims.exe")
			cmd := testenv.Command(t, testenv.GoToolPath(t), append([]string{"build", "-o", exe, "-tags=goownership.nogc,goownership.heap,goownership.claims",
				"-gcflags=all=" + test.setting, "-toolexec=" + testenv.Executable(t)}, files...)...)
			cmd.Env = append(cmd.Environ(), "LIFETIME_TEST_TOOLEXEC=1", "CGO_ENABLED=0")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			compare(t, exe)
		})
	}
	t.Logf("%d calls, of which %d get to generic code and %d to a type from a dictionary", len(want), generic, dynamic)
	if *randomFuncs >= 400 && (generic == 0 || dynamic == 0) {
		t.Error("the calls leave out generic code")
	}
}

var coinName = regexp.MustCompile(`\bcoin\b`)

// compiledProgram turns a program for the interpreter into one that can be
// compiled with testdata/driver and testdata/dep. The outcomes of coin are
// given there, and goroutines run after the function that starts them.
func compiledProgram(src string) string {
	src = strings.Replace(src, "package p\n", "package main\n", 1)
	src = strings.Replace(src, "import \"dep\"\n", "", 1)
	src = strings.ReplaceAll(src, "dep.", "")
	src = strings.Replace(src, " p.betweenBody\n", " main.betweenBody\n", 1)
	src = strings.Replace(src, "var coin bool\n", "", 1)
	src = coinName.ReplaceAllString(src, "toss()")
	src = strings.ReplaceAll(src, "go func() {", "later(func() {")
	return strings.ReplaceAll(src, "}() // go", "})")
}

// describe formats the outcome of a call for comparison with the compiled
// program. It has the values of the results, parameters and package-level
// variables, with everything that can be reached from there.
func (w *world) describe(fn *ir.Func, args, results [][]pointer, panicked bool) string {
	d := &describer{seen: make(map[pointer]int), node: fn.Type().Params()[0].Type}
	if panicked {
		d.WriteString("panic")
	}
	for i, vals := range results {
		d.value(vals[0], fn.Type().Result(i).Type)
		d.WriteByte(' ')
	}
	for i, vals := range args {
		d.value(vals[0], fn.Type().Param(i).Type)
		d.WriteByte(' ')
	}
	d.value(w.globals.words[0], d.node)
	fmt.Fprintf(d, " %q", w.globals.words[2].text)
	return d.String()
}

type describer struct {
	strings.Builder
	seen map[pointer]int
	node *types.Type // *node
}

func (d *describer) value(p pointer, t *types.Type) {
	switch {
	case t.IsString(), isBytes(t):
		fmt.Fprintf(d, "%q", p.text)
	case t.IsInterface():
		if p.typ == nil {
			d.WriteString("nil")
			return
		}
		fmt.Fprintf(d, "any:")
		switch t := p.typ; {
		case t == errorType():
			d.WriteString("error")
		case t.IsInteger():
			d.WriteString(p.text)
		case types.IsDirectIface(t):
			d.value(p, t)
		case p.mem == nil:
			d.value(pointer{text: p.text}, t)
		case t.IsStruct():
			d.fields(p)
		default:
			d.value(p.mem.words[0], t)
		}
	case t.IsSlice():
		d.WriteString("[")
		for i := range p.len {
			d.value(p.mem.at(p.off, p.elem+i, 1)[0], t.Elem())
			d.WriteByte(' ')
		}
		d.WriteString("]")
	case t.IsMap():
		var keys []string
		elems := make(map[string]pointer)
		if p.mem != nil {
			for _, e := range p.mem.entries {
				if e != nil {
					keys = append(keys, e.words[0].text)
					elems[e.words[0].text] = e.words[1]
				}
			}
		}
		slices.Sort(keys)
		d.WriteString("map[")
		for _, k := range keys {
			fmt.Fprintf(d, "%q:", k)
			d.value(elems[k], t.Elem())
			d.WriteByte(' ')
		}
		d.WriteString("]")
	case p.mem == nil:
		d.WriteString("nil")
	case t.Kind() == types.TFUNC:
		d.WriteString("func")
	case t.IsChan():
		d.WriteString("chan[")
		for _, e := range p.mem.entries {
			d.value(e.words[0], t.Elem())
			d.WriteByte(' ')
		}
		d.WriteString("]")
	case t.Elem().IsPtr():
		d.WriteString("&")
		d.value(p.mem.at(p.off, p.elem, 1)[0], t.Elem())
	default:
		k := pointer{mem: p.mem, off: p.off, elem: p.elem}
		if n, ok := d.seen[k]; ok {
			fmt.Fprintf(d, "#%d", n)
			return
		}
		d.seen[k] = len(d.seen)
		fmt.Fprintf(d, "#%d", d.seen[k])
		d.fields(p)
	}
}

// fields describes a value of type node.
func (d *describer) fields(p pointer) {
	d.WriteString("{")
	off := p.off
	for _, f := range d.node.Elem().Fields() {
		t, n := f.Type, int32(1)
		if t.IsArray() {
			t, n = t.Elem(), int32(t.NumElem())
		}
		if len(shapeOf(t)) == 0 {
			continue
		}
		for i := range n {
			d.value(p.mem.at(off, i, 1)[0], t)
			d.WriteByte(' ')
		}
		off++
	}
	d.WriteString("}")
}
