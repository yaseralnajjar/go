// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"bufio"
	"flag"
	"internal/testenv"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"cmd/compile/internal/amd64"
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/noder"
	"cmd/compile/internal/rttype"
	"cmd/compile/internal/ssagen"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/obj"
)

var (
	randomSeed  = flag.Int64("seed", 1, "seed for random functions")
	randomFuncs = flag.Int("funcs", 400, "number of random functions")
)

// Compile runs the compiler that is linked into the test. It returns what
// the compiler prints, and the object file.
func Compile(t *testing.T, args ...string) (out, obj []byte) {
	t.Helper()
	name := filepath.Join(t.TempDir(), "x.o")
	cmd := testenv.Command(t, testenv.Executable(t), append([]string{"-c=1", "-o", name}, args...)...)
	cmd.Env = append(cmd.Environ(), "LIFETIME_TEST_COMPILE=1", "GOROOT="+testenv.GOROOT(t), "GOOS=linux", "GOARCH=amd64")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("compile %v: %v\n%s", args, err, out)
	}
	obj, err = os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return out, obj
}

var (
	depFile   = filepath.Join("testdata", "dep", "dep.go")
	formsFile = filepath.Join("testdata", "forms.go")
)

// ImportDep compiles testdata/dep and returns the flag that makes it
// available for import.
func ImportDep(t *testing.T) string {
	t.Helper()
	_, obj := Compile(t, "-p=dep", depFile)
	dir := t.TempDir()
	dep, cfg := filepath.Join(dir, "dep.o"), filepath.Join(dir, "importcfg")
	if err := os.WriteFile(dep, obj, 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, []byte("packagefile dep="+dep+"\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	return "-importcfg=" + cfg
}

// load returns the functions of testdata/forms.go and of the random
// program. They import testdata/dep. The package also has a copy of its
// functions, to be executed when the originals are called. The front end
// can load only one package per process.
func load(t *testing.T) []*ir.Func {
	t.Helper()
	loadOnce.Do(func() {
		file := filepath.Join(t.TempDir(), "random.go")
		if err := os.WriteFile(file, []byte(randomProgram(*randomSeed, *randomFuncs)), 0o666); err != nil {
			t.Fatal(err)
		}
		dep := filepath.Join(t.TempDir(), "dep.go")
		if err := os.WriteFile(dep, []byte(depSource(t, "p")), 0o666); err != nil {
			t.Fatal(err)
		}
		loadPackage("-p=p", ImportDep(t), file, formsFile, dep)
		helpers = make(map[string]*ir.Func)
		uses := variableUses(typecheck.Target.Funcs)
		byReference = make(map[*ir.Name]bool)
		mayShare = make(map[ir.Node]bool)
		for _, fn := range typecheck.Target.Funcs {
			helpers[fn.Sym().Name] = fn
			maps.Copy(mayShare, inPlace(fn))
			for _, cv := range fn.ClosureVars {
				v := cv.Canonical()
				byReference[v] = v.Addrtaken() || uses[v]&useAssigned != 0 || v.Class == ir.PPARAMOUT || v.Type().Size() > 128
			}
		}
	})
	if typecheck.Target == nil {
		t.Fatal("the package did not load")
	}
	return typecheck.Target.Funcs
}

var loadOnce sync.Once

// depSource returns the source of testdata/dep as a part of package pkg.
func depSource(t *testing.T, pkg string) string {
	t.Helper()
	src, err := os.ReadFile(depFile)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(src), "\npackage dep\n", "\npackage "+pkg+"\n", 1)
	return strings.ReplaceAll(text, " dep.", " "+pkg+".") // in linkname directives
}

// local returns the function of the package that has the body of fn. If fn is
// only a declaration, that is the function whose name has Body at the end.
func local(fn *ir.Func) *ir.Func {
	if body := helpers[fn.Sym().Name+"Body"]; body != nil {
		return body
	}
	if fn.Sym().Pkg != types.LocalPkg {
		return helpers[fn.Sym().Name]
	}
	return fn
}

// loadPackage does what gc.Main does before ownership checking.
func loadPackage(args ...string) {
	defer func(args []string, set *flag.FlagSet) { os.Args, flag.CommandLine = args, set }(os.Args, flag.CommandLine)
	os.Args = append([]string{"compile"}, args...)
	flag.CommandLine = flag.NewFlagSet("compile", flag.ExitOnError)

	amd64.Init(&ssagen.Arch)
	base.Ctxt = obj.Linknew(ssagen.Arch.LinkArch)
	base.Ctxt.DiagFunc = base.Errorf
	base.Ctxt.DiagFlush = base.FlushErrors
	base.Ctxt.Bso = bufio.NewWriter(os.Stdout)
	base.ParseFlags()

	types.LocalPkg = types.NewPkg(base.Ctxt.Pkgpath, "")
	types.BuiltinPkg = types.NewPkg("go.builtin", "")
	types.UnsafePkg = types.NewPkg("unsafe", "unsafe")
	ir.Pkgs.Runtime = types.NewPkg("go.runtime", "runtime")
	ir.Pkgs.InternalMaps = types.NewPkg("go.internal/runtime/maps", "internal/runtime/maps")
	ir.Pkgs.Itab = types.NewPkg("go.itab", "go.itab")
	ir.Pkgs.Go = types.NewPkg("go", "")
	types.ParseLangFlag()
	ssagen.Arch.LinkArch.Init(base.Ctxt)
	ir.IsIntrinsicCall = ssagen.IsIntrinsicCall
	ir.IsIntrinsicSym = ssagen.IsIntrinsicSym
	types.PtrSize = ssagen.Arch.LinkArch.PtrSize
	types.RegSize = ssagen.Arch.LinkArch.RegSize
	types.MaxWidth = ssagen.Arch.MAXWIDTH
	typecheck.Target = ir.NewPackage(false)
	typecheck.InitUniverse()
	typecheck.InitRuntime()
	rttype.Init()
	ssagen.InitTables()
	noder.LoadPackage(flag.Args())
	base.ExitIfErrors()
}
