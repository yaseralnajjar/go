// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package runtime_test

import (
	"bytes"
	"debug/elf"
	"debug/gosym"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"internal/testenv"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// noGCTag selects the runtime without a garbage collector.
const noGCTag = "-tags=goownership.nogc"

// TestNoGCOrdinary checks that an ordinary runtime does not depend on the code
// for a runtime without a garbage collector. It must be the same, byte for
// byte, if that code is replaced by spaces. The same goes for the packages of
// sync, which have code for objects that are released one by one.
func TestNoGCOrdinary(t *testing.T) {
	testNoGCUnused(t, "", "nogc", "ownheap", "ownclaims")
}

// TestNoGCWithoutOwnHeap checks the same for a runtime without a garbage
// collector and the code for objects that are released one by one.
func TestNoGCWithoutOwnHeap(t *testing.T) {
	testNoGCUnused(t, noGCTag, "ownheap", "ownclaims")
}

// TestOwnHeapWithoutClaims checks the same for a runtime in which each object has
// one owner and the code for claims.
func TestOwnHeapWithoutClaims(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode; compiles package runtime")
	}
	t.Parallel()
	testNoGCUnusedIn(t, "runtime", ownHeapTags, "ownclaims")
}

// testNoGCUnused checks that packages built with the given flag do not depend
// on the code for the given constants, which must be false in them.
func testNoGCUnused(t *testing.T, flag string, consts ...string) {
	if testing.Short() {
		t.Skip("skipping in short mode; compiles package runtime")
	}
	t.Parallel()
	for _, pkg := range []string{"runtime", "internal/sync", "sync"} {
		testNoGCUnusedIn(t, pkg, flag, consts...)
	}
}

func testNoGCUnusedIn(t *testing.T, pkg, flag string, consts ...string) {
	files, err := filepath.Glob(filepath.Join("..", filepath.FromSlash(pkg), "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	with, without := make(map[string][]byte), make(map[string][]byte)
	for _, name := range files {
		// The constants themselves are defined in x.go and x0.go.
		base := strings.TrimSuffix(filepath.Base(name), ".go")
		if strings.HasSuffix(base, "_test") || slices.Contains(consts, strings.TrimSuffix(base, "0")) {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if blanked := blankNoGC(t, name, src, consts); !bytes.Equal(src, blanked) {
			with[name], without[name] = src, blanked
		}
	}
	if len(with) == 0 {
		t.Fatalf("package %s: found no use of %v", pkg, consts)
	}

	a, b := buildNoGC(t, pkg, flag, with), buildNoGC(t, pkg, flag, without)
	if !bytes.Equal(a, b) {
		i := 0
		for i < min(len(a), len(b)) && a[i] == b[i] {
			i++
		}
		excerpt := func(data []byte) []byte { return data[max(i-100, 0):min(i+100, len(data))] }
		t.Errorf("package %s differs at offset %d without the code for %v:\nwith:    %q\nwithout: %q", pkg, i, consts, excerpt(a), excerpt(b))
	}
}

// buildNoGC returns the archive of a package built with the given flag, if any,
// in which the given files are replaced, without its build ID.
func buildNoGC(t *testing.T, pkg, flag string, files map[string][]byte) []byte {
	testenv.MustHaveGoBuild(t)
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		name = filepath.Join(dir, name)
		if err := os.WriteFile(name, data, 0o666); err != nil {
			t.Fatal(err)
		}
		return name
	}

	overlay := struct{ Replace map[string]string }{make(map[string]string)}
	for name, src := range files {
		abs, err := filepath.Abs(name)
		if err != nil {
			t.Fatal(err)
		}
		// The archive has the names of files in an overlay in another form.
		// Change each file, or an archive built without the overlay may
		// be found in the build cache.
		overlay.Replace[abs] = write(filepath.Base(name), append(src, "//\n"...))
	}
	js, err := json.Marshal(overlay)
	if err != nil {
		t.Fatal(err)
	}

	archive := filepath.Join(dir, "x.a")
	cmd := testenv.Command(t, testenv.GoToolPath(t), "build", "-o", archive, "-overlay="+write("overlay.json", js))
	if flag != "" {
		cmd.Args = append(cmd.Args, flag)
	}
	cmd.Args = append(cmd.Args, pkg)
	if out, err := testenv.CleanCmdEnv(cmd).CombinedOutput(); err != nil {
		t.Fatalf("%v: %v\n%s", cmd, err, out)
	}
	data, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	// The build ID contains a hash of the source.
	return regexp.MustCompile(`build id "[^"]*"`).ReplaceAll(data, nil)
}

// blankNoGC replaces code that depends on nogc, or another one of the given
// constants, by spaces, assuming that they are false. All other code keeps its
// position.
func blankNoGC(t *testing.T, name string, src []byte, consts []string) []byte {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	out := bytes.Clone(src)
	blank := func(from, to token.Pos) {
		for i := fset.Position(from).Offset; i < fset.Position(to).Offset; i++ {
			if out[i] != '\n' {
				out[i] = ' '
			}
		}
	}
	isNoGC := func(x ast.Expr) bool {
		id, ok := x.(*ast.Ident)
		return ok && slices.Contains(consts, id.Name)
	}
	isNotNoGC := func(x ast.Expr) bool {
		not, ok := x.(*ast.UnaryExpr)
		return ok && not.Op == token.NOT && isNoGC(not.X)
	}
	// first returns the first operand in a chain of && or ||.
	first := func(x ast.Expr, op token.Token) ast.Expr {
		for {
			b, ok := x.(*ast.BinaryExpr)
			if !ok || b.Op != op {
				return x
			}
			x = b.X
		}
	}
	uses := 0
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.IfStmt:
			switch {
			case n.Init != nil:
			case isNoGC(first(n.Cond, token.LAND)) && n.Else == nil: // if nogc { ... }, if nogc && ... { ... }
				uses--
				blank(n.Pos(), n.End())
			case isNoGC(first(n.Cond, token.LAND)): // if nogc { ... } else ...
				uses--
				blank(n.Pos(), n.Else.Pos())
			case isNotNoGC(first(n.Cond, token.LOR)) && n.Else == nil: // if !nogc { ... }, if !nogc || ... { ... }
				uses--
				blank(n.Pos(), n.Body.Pos())
			}
		case *ast.BinaryExpr:
			if n.Op == token.LAND && isNotNoGC(n.X) || n.Op == token.LOR && isNoGC(n.X) { // !nogc && ..., nogc || ...
				uses--
				blank(n.Pos(), n.Y.Pos())
			}
		case *ast.UnaryExpr:
			if i := fset.Position(n.Pos()).Offset; isNotNoGC(n) && out[i] == '!' { // !nogc elsewhere
				uses--
				blank(n.Pos(), n.End())
				copy(out[i:], "true")
			}
		case *ast.Ident:
			if isNoGC(n) {
				uses++
			}
		}
		return true
	})
	if uses != 0 {
		t.Errorf("%s: this test does not understand each use of %v", name, consts)
	}
	return out
}

// TestNoGCSymbols checks that programs are linked without the collector.
func TestNoGCSymbols(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("skipping; reads an ELF file")
	}
	t.Parallel()

	// Functions of the collector that every ordinary program has.
	collector := []string{
		"gcStart", "gcMarkDone", "gcMarkTermination",
		"gcBgMarkStartWorkers", "gcBgMarkWorker", "gcDrain", "gcAssistAlloc",
		"markroot", "scanstack", "scanblock", "greyobject", "wbBufFlush1",
		"gcSweep", "bgsweep", "sweepone", "(*sweepLocked).sweep", "(*mheap).reclaim",
	}

	// The files of the collector also have the scavenger, which is still in
	// use, and the functions below, none of which marks or sweeps.
	collectorFile := regexp.MustCompile(`^mgc`)
	const scavenger = "mgcscavenge.go"
	allowed := map[string]bool{
		"GC": true, // calls trim

		// These start the scavenger.
		"gcinit":           true,
		"gcenable":         true,
		"gcenable.gowrap1": true,

		"markrootFreeGStacks":        true, // used by trim
		"gcDumpObject":               true, // reports a bad pointer
		"fmtNSAsMS":                  true, // used by inittrace
		"spanInlineMarkBits.init":    true, // called for a new span
		"(*spanInlineMarkBits).init": true,
		"(*spanQueue).destroy":       true, // called when a P is destroyed
		"(*spanSPMC).deinit":         true,

		// These account for memory, and implement debug.SetGCPercent and
		// debug.SetMemoryLimit.
		"readGOGC":                                 true,
		"readGOMEMLIMIT":                           true,
		"setGCPercent.func1":                       true,
		"setMemoryLimit.func1":                     true,
		"gcControllerCommit":                       true,
		"gcPaceSweeper":                            true,
		"(*gcControllerState).init":                true,
		"(*gcControllerState).commit":              true,
		"(*gcControllerState).update":              true,
		"(*gcControllerState).trigger":             true,
		"(*gcControllerState).heapGoalInternal":    true,
		"(*gcControllerState).memoryLimitHeapGoal": true,

		// These limit the CPU time of allocations that scavenge.
		"(*gcCPULimiterState).accumulate":    true,
		"(*gcCPULimiterState).resetCapacity": true,
		"(*gcCPULimiterState).updateLocked":  true,
		"(*limiterEvent).consume":            true,
		"(*limiterEvent).stop":               true,

		// These return at once.
		"deductSweepCredit": true, // nothing sets a ratio
		"gcWaitOnMark":      true, // called by debug.SetGCPercent; no mark phase is running
		"(*gcControllerState).releaseNextGCMarkWorker": true,
	}

	for _, prog := range []string{"testprog", "testprognet"} {
		t.Run(prog, func(t *testing.T) {
			t.Parallel()
			exe, err := buildTestProg(t, prog)
			if err != nil {
				t.Fatal(err)
			}
			ordinary := runtimeFuncs(t, exe)
			exe, err = buildTestProg(t, prog, noGCTag)
			if err != nil {
				t.Fatal(err)
			}
			funcs := runtimeFuncs(t, exe)
			for _, name := range collector {
				if ordinary[name] == "" {
					t.Errorf("%s is not in an ordinary program; has it been renamed?", name)
				}
				if file := funcs[name]; file != "" {
					t.Errorf("found %s from %s", name, file)
				}
			}
			for name, file := range funcs {
				if collectorFile.MatchString(file) && file != scavenger && !allowed[name] {
					t.Errorf("found %s from %s", name, file)
				}
			}
		})
	}
}

// TestNoGCTrim checks that memory that the runtime itself keeps returns to the
// operating system, and that an idle program is left alone.
func TestNoGCTrim(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("skipping; reads /proc")
	}
	if testing.Short() {
		t.Skip("skipping in short mode; waits for periodic trims")
	}
	runNoGC(t, "NoGCTrim", "NoGCShrink", "NoGCIdle", "NoGCScavenge")
}

// TestNoGCRecords checks that the runtime does not leak its own records, and
// that they can be reused.
func TestNoGCRecords(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("skipping; other systems do not reuse the records of threads")
	}
	runNoGC(t, "NoGCRecords", "NoGCThreads", "NoGCBubble")
}

// TestNoGCProfile checks the profiles that an ordinary runtime updates in a GC
// cycle.
func TestNoGCProfile(t *testing.T) {
	runNoGC(t, "NoGCProfile")
}

// runNoGC runs functions of testprog without a garbage collector.
func runNoGC(t *testing.T, names ...string) {
	exe, err := buildTestProg(t, "testprog", noGCTag)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out := runBuiltTestProg(t, exe, name)
			if !strings.HasSuffix(out, "OK\n") {
				t.Fatalf("output:\n%s\nwant OK at the end", out)
			}
			t.Logf("output:\n%s", out)
		})
	}
}

// runtimeFuncs returns the functions of package runtime in an executable, and
// the file that each is from.
func runtimeFuncs(t *testing.T, exe string) map[string]string {
	f, err := elf.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	text, pcln := f.Section(".text"), f.Section(".gopclntab")
	if text == nil || pcln == nil {
		t.Fatalf("%s: missing section", exe)
	}
	data, err := pcln.Data()
	if err != nil {
		t.Fatal(err)
	}
	tab, err := gosym.NewTable(nil, gosym.NewLineTable(data, text.Addr))
	if err != nil {
		t.Fatal(err)
	}
	funcs := make(map[string]string)
	for _, fn := range tab.Funcs {
		if name, ok := strings.CutPrefix(fn.Name, "runtime."); ok {
			file, _, _ := tab.PCToLine(fn.Entry)
			funcs[name] = filepath.Base(file)
		}
	}
	return funcs
}
