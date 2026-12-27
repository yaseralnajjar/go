// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"flag"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	gotypes "go/types"
	"internal/testenv"
	"maps"
	"math/bits"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unsafe"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// The random program can be split into packages, so that calls between them
// depend on exported summaries. The last package is the one that the tests
// load. The others are called lib0, lib1 and so on. They have all types and
// variables, the functions of the prelude, and the first of the random
// functions. Other packages use some of these through a declaration of their
// own, which go:linkname connects with the function.

var (
	splitParts = flag.Int("split", 0, "split the random program into this number of packages")
	faultStep  = flag.Int("faultstep", 1, "make only one in this number of the errors in summaries")
)

// TestSplit runs the tests that execute plans with split programs.
func TestSplit(t *testing.T) {
	if *splitParts != 0 {
		t.Skip("the program is split already")
	}
	for _, parts := range []int{2, 3} {
		t.Run(strconv.Itoa(parts), func(t *testing.T) {
			funcs, step := *randomFuncs, 1
			if testing.Short() {
				funcs, step = min(funcs, shortFuncs), 10
			}
			cmd := testenv.Command(t, testenv.Executable(t), "-test.v",
				"-test.run=^(TestDifferential|TestOutlines|TestContract|TestImported.*|TestSplitCompiled)$",
				fmt.Sprintf("-split=%d", parts), fmt.Sprintf("-seed=%d", *randomSeed),
				fmt.Sprintf("-funcs=%d", funcs), fmt.Sprintf("-faultstep=%d", step))
			out, err := cmd.CombinedOutput()
			t.Logf("%s", out)
			if err != nil {
				t.Error(err)
			}
		})
	}
}

// A splitter divides a program, which is one file.
type splitter struct {
	src     string
	fset    *token.FileSet
	file    *ast.File
	info    *gotypes.Info
	pkg     *gotypes.Package
	home    map[string]int // by top-level name: the number of its package
	parts   int
	imports []string        // that any package may need, besides the other packages
	links   map[string]bool // functions that the package being written declares
}

type importerFunc func(path string) (*gotypes.Package, error)

func (f importerFunc) Import(path string) (*gotypes.Package, error) { return f(path) }

// newSplitter prepares the program src, which is the random program followed
// by other declarations. The names in last go to the last package, as do the
// random functions of testdata/forms.go.
func newSplitter(t *testing.T, src string, parts int, last ...string) *splitter {
	t.Helper()
	s := &splitter{
		src: src, fset: token.NewFileSet(), home: make(map[string]int), parts: parts,
		info: &gotypes.Info{Defs: make(map[*ast.Ident]gotypes.Object), Uses: make(map[*ast.Ident]gotypes.Object)},
	}
	parse := func(name, src string) *ast.File {
		f, err := parser.ParseFile(s.fset, name, src, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	std := importer.ForCompiler(s.fset, "source", nil)
	conf := &gotypes.Config{Importer: importerFunc(func(path string) (*gotypes.Package, error) {
		if path != "dep" {
			return std.Import(path)
		}
		conf := &gotypes.Config{Importer: std}
		return conf.Check("dep", s.fset, []*ast.File{parse("dep.go", depSource(t, "dep"))}, nil)
	})}
	s.file = parse("p.go", src)
	pkg, err := conf.Check("p", s.fset, []*ast.File{s.file}, s.info)
	if err != nil {
		t.Fatal(err)
	}
	s.pkg = pkg
	for _, x := range s.file.Imports {
		path, _ := strconv.Unquote(x.Path.Value)
		s.imports = append(s.imports, path)
	}
	for _, name := range pkg.Scope().Names() {
		if m := numbered.FindStringSubmatch(name); m != nil {
			n, _ := strconv.Atoi(m[1])
			s.home[name] = n * parts / *randomFuncs
		} else if strings.HasPrefix(name, "random") || slices.Contains(last, name) {
			s.home[name] = parts - 1
		}
	}
	return s
}

func libName(i int) string { return fmt.Sprintf("lib%d", i) }

func exported(name string) string { return strings.ToUpper(name[:1]) + name[1:] }

// linkPrefix is what the names of declarations without a body have in front of
// the exported name of the function.
const linkPrefix = "linked"

// symbolOf returns the linker symbol of the function called name, if other
// packages use it through go:linkname, or "". Not all of these symbols have the
// name of the function.
func (s *splitter) symbolOf(name string) string {
	m := numbered.FindStringSubmatch(name)
	if m == nil || !strings.HasPrefix(name, "random") || s.home[name] == s.parts-1 {
		return ""
	}
	switch n, _ := strconv.Atoi(m[1]); n % 4 {
	case 0:
		return libName(s.home[name]) + "." + exported(name)
	case 2:
		return "elsewhere." + name
	}
	return ""
}

// A sourceEdit replaces a part of the source.
type sourceEdit struct {
	lo, hi token.Pos
	text   string
}

// ident returns what stands for id in package in. If copied is set, it is part
// of a copy, which calls other copies.
func (s *splitter) ident(id *ast.Ident, in int, copied bool) string {
	obj := s.info.Uses[id]
	if obj == nil {
		obj = s.info.Defs[id]
	}
	if obj == nil || obj.Pkg() != s.pkg {
		return id.Name
	}
	fn, isFunc := obj.(*gotypes.Func)
	field, isVar := obj.(*gotypes.Var)
	home := s.home[obj.Name()]
	switch {
	case isVar && field.IsField(), isFunc && fn.Signature().Recv() != nil:
		return exported(id.Name)
	case obj.Parent() != s.pkg.Scope():
		return id.Name
	case copied && isFunc && home == in, home == s.parts-1:
		return id.Name
	case !copied && home == in:
		return exported(id.Name)
	case !copied && isFunc && s.symbolOf(id.Name) != "":
		s.links[id.Name] = true
		return linkPrefix + exported(id.Name)
	}
	return libName(home) + "." + exported(id.Name)
}

// declaration returns the text of d for package in, or a copy of it for the
// last package. A copy does what the original does, with the same calls.
func (s *splitter) declaration(d ast.Decl, in int, copied bool) string {
	var edits []sourceEdit
	names := func(n ast.Node) {
		ast.Inspect(n, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				edits = append(edits, sourceEdit{id.Pos(), id.End(), s.ident(id, in, copied)})
			}
			return true
		})
	}
	lo := d.Pos()
	f, ok := d.(*ast.FuncDecl)
	if ok && f.Doc != nil {
		lo = f.Doc.Pos()
	}
	if ok && copied && f.Recv != nil {
		// A type of another package cannot have a method here.
		x, star := f.Recv.List[0].Type, ""
		if p, ok := x.(*ast.StarExpr); ok {
			x, star = p.X, "*"
		}
		name, recv := f.Recv.List[0].Names[0].Name, x.(*ast.Ident)
		edits = append(edits,
			sourceEdit{f.Recv.Pos(), f.Recv.End(), fmt.Sprintf("(%s0 %s%sCopy)", name, star, recv.Name)},
			sourceEdit{f.Body.Lbrace, f.Body.Lbrace + 1, fmt.Sprintf("{ %s := (%s%s)(%s0); _ = %s;", name, star, s.ident(recv, in, copied), name, name)})
		names(f.Name)
		names(f.Type)
		names(f.Body)
	} else {
		names(d)
	}
	slices.SortFunc(edits, func(a, b sourceEdit) int { return int(a.lo - b.lo) })
	var b strings.Builder
	offset := func(p token.Pos) int { return s.fset.Position(p).Offset }
	at := offset(lo)
	for _, e := range edits {
		b.WriteString(s.src[at:offset(e.lo)])
		b.WriteString(e.text)
		at = offset(e.hi)
	}
	b.WriteString(s.src[at:offset(d.End())])
	b.WriteString("\n")
	if in == s.parts-1 || copied {
		return b.String()
	}
	if ok && s.homeOf(d) == in {
		if symbol := s.symbolOf(f.Name.Name); symbol != "" {
			return fmt.Sprintf("//go:linkname %s %s\n%s", exported(f.Name.Name), symbol, &b)
		}
	}
	return strings.Replace(b.String(), "between p.betweenBody", "Between "+libName(in)+".BetweenBody", 1)
}

// homeOf returns the number of the package that d goes to.
func (s *splitter) homeOf(d ast.Decl) int {
	switch d := d.(type) {
	case *ast.FuncDecl:
		if d.Recv == nil {
			return s.home[d.Name.Name]
		}
		x := d.Recv.List[0].Type
		if p, ok := x.(*ast.StarExpr); ok {
			x = p.X
		}
		if g, ok := x.(*ast.IndexExpr); ok {
			x = g.X
		}
		return s.home[x.(*ast.Ident).Name]
	case *ast.GenDecl:
		switch x := d.Specs[0].(type) {
		case *ast.TypeSpec:
			return s.home[x.Name.Name]
		case *ast.ValueSpec:
			return s.home[x.Names[0].Name]
		}
	}
	return -1 // an import
}

// source returns the text of package in.
func (s *splitter) source(in int, name string) string {
	var b strings.Builder
	s.links = make(map[string]bool)
	for _, d := range s.file.Decls {
		if s.homeOf(d) == in {
			b.WriteString(s.declaration(d, in, false))
		}
	}
	for _, d := range s.file.Decls {
		if f, ok := d.(*ast.FuncDecl); ok && f.Recv == nil && s.links[f.Name.Name] {
			fmt.Fprintf(&b, "//go:linkname %s%s %s\n", linkPrefix, exported(f.Name.Name), s.symbolOf(f.Name.Name))
			b.WriteString(s.declaration(&ast.FuncDecl{Name: f.Name, Type: f.Type}, in, false))
		}
	}
	return s.header(name, b.String())
}

// header returns a file with the given declarations.
func (s *splitter) header(name, decls string) string {
	text := "package " + name + "\n\nimport _ \"unsafe\"\n"
	imports := slices.Clone(s.imports)
	for i := range s.parts {
		imports = append(imports, libName(i))
	}
	for _, path := range imports {
		if path != name && regexp.MustCompile(`\b`+filepath.Base(path)+`\.`).MatchString(decls) {
			text += fmt.Sprintf("import %q\n", path)
		}
	}
	return text + "\n" + decls
}

// copies returns copies of the functions of all packages but the last. The
// interpreter and the machine run them when the originals are called. The
// methods that outer gets from the node in it have no declarations.
func (s *splitter) copies(name string) string {
	var b strings.Builder
	b.WriteString("type nodeCopy lib0.Node\ntype outerCopy lib0.Outer\n")
	for _, m := range []string{"Link", "Self", "Expose", "First"} {
		fmt.Fprintf(&b, "func (o outerCopy) %s(q *lib0.Node) *lib0.Node { return o.Node.%s(q) }\n", m, m)
	}
	for _, d := range s.file.Decls {
		f, ok := d.(*ast.FuncDecl)
		if !ok || s.homeOf(d) == s.parts-1 {
			continue
		}
		if f.Recv != nil && strings.Contains(s.src[s.fset.Position(f.Recv.Pos()).Offset:s.fset.Position(f.Recv.End()).Offset], "[") {
			continue // the instances are in the package that uses them
		}
		b.WriteString(s.declaration(d, s.homeOf(d), true))
	}
	return s.header(name, b.String())
}

// buildLibs compiles testdata/dep and all packages but the last. It returns
// the lines of an importcfg for them. The lines in imports are for what these
// packages import.
func (s *splitter) buildLibs(t *testing.T, dir, setting, imports string) string {
	t.Helper()
	compile := func(name, src string) {
		file, obj, cfg := filepath.Join(dir, name+".go"), filepath.Join(dir, name+".o"), filepath.Join(dir, name+".cfg")
		writeFile(t, file, src)
		writeFile(t, cfg, imports)
		out, data := Compile(t, "-p="+name, setting, "-importcfg="+cfg, file)
		logLowered(t, name, out)
		writeFile(t, obj, string(data))
		imports += fmt.Sprintf("packagefile %s=%s\n", name, obj)
	}
	compile("dep", depSource(t, "dep"))
	for i := range s.parts - 1 {
		compile(libName(i), s.source(i, libName(i)))
	}
	return imports
}

// logLowered logs the number of sites with releases in a package.
func logLowered(t *testing.T, name string, out []byte) {
	for line := range strings.Lines(string(out)) {
		if strings.HasPrefix(line, "lowered: ") {
			t.Logf("%s %s", name, strings.TrimSpace(line))
		}
	}
}

func writeFile(t *testing.T, name, text string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(text), 0o666); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, name string) string {
	t.Helper()
	text, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// declsAfter returns the part of src that follows mark.
func declsAfter(t *testing.T, src, mark string) string {
	t.Helper()
	_, decls, ok := strings.Cut(src, mark)
	if !ok {
		t.Fatalf("no %q in the source", mark)
	}
	return decls
}

// wholeProgram returns the random program with testdata/forms.go.
func wholeProgram(t *testing.T) string {
	return randomProgram(*randomSeed, *randomFuncs) + declsAfter(t, readFile(t, formsFile), "\nimport \"dep\"\n")
}

// loadSplit does what load does, with the split program.
func loadSplit(t *testing.T) {
	s := newSplitter(t, wholeProgram(t), *splitParts)
	dir := t.TempDir()
	cfg := filepath.Join(dir, "p.cfg")
	writeFile(t, cfg, s.buildLibs(t, dir, "-d=lowerlifetime=2", ""))
	files := map[string]string{"p.go": s.source(s.parts-1, "p"), "copies.go": s.copies("p"), "pdep.go": depSource(t, "p")}
	args := []string{"-p=p", "-importcfg=" + cfg}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		writeFile(t, filepath.Join(dir, name), files[name])
		args = append(args, filepath.Join(dir, name))
	}
	loadPackage(args...)
	helpers = make(map[string]*ir.Func)
	for _, fn := range typecheck.Target.Funcs {
		helpers[fn.Sym().Name] = fn
	}
	// The names of the originals in the other packages, and of instances of
	// generic functions from there.
	for _, fn := range typecheck.Target.Funcs {
		name := strings.NewReplacer("nodeCopy", "Node", "outerCopy", "Outer").Replace(fn.Sym().Name)
		if fn.Sym().Pkg != types.LocalPkg {
			helpers["lib."+name] = fn
		} else if name != fn.Sym().Name || name != exported(name) {
			helpers["lib."+exported(name)] = fn
		}
	}
}

func needSplit(t *testing.T) {
	if *splitParts == 0 {
		t.Skip("needs a split program, see TestSplit")
	}
}

// TestImportedSummaries checks that the summaries in the export data are those
// that the analysis finds for the copies of the same functions here.
func TestImportedSummaries(t *testing.T) {
	needSplit(t)
	p := analyze(load(t))
	u := newUser(t, p)
	// A copy calls the methods of the original types. Their summaries have no
	// outlines here, as they do for the original, so the results may differ.
	other := make(map[*ir.Func]bool)
	for _, r := range p.order {
		other[r.fn] = slices.ContainsFunc(u.uses[r.fn], func(f *ir.Func) bool {
			return other[f] || p.imports[f] != nil && strings.HasPrefix(f.Sym().Pkg.Path, "lib")
		})
	}
	n, others, differ, linked := 0, 0, 0, 0
	for fn, sum := range p.imports {
		r := p.results[local(fn)]
		if r == nil || strings.HasSuffix(r.fn.Sym().Name, "Body") {
			continue // of the standard library, or only a promise
		}
		if fn.Sym().Pkg == types.LocalPkg {
			linked++
		}
		got, want := flat(sum), flat(&r.solved.effect)
		switch {
		case typecheck.Target.Lifetimes[fn] == "":
			t.Errorf("%v has no summary in the export data", fn)
		case other[r.fn]:
			if others++; got != want {
				differ++
			}
		default:
			if n++; got != want {
				t.Errorf("%v:\n%s imported\n%s for the copy", fn, got, want)
			}
		}
	}
	t.Logf("%d functions, and %d that call methods, of which %d differ; %d are declared here", n, others, differ, linked)
	if n == 0 || linked == 0 {
		t.Error("no function has an imported summary, or none that is declared here")
	}
}

// eachClaim calls f for each bit that is set in v, a part of a summary. While f
// runs the bit is not set, so the summary claims more than it should.
func eachClaim(v reflect.Value, name string, f func(name string)) {
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			x := v.Field(i)
			x = reflect.NewAt(x.Type(), unsafe.Pointer(x.UnsafeAddr())).Elem()
			if field := v.Type().Field(i).Name; field != "params" && field != "types" && field != "out" {
				eachClaim(x, name+" "+field, f)
			}
		}
	case reflect.Slice:
		for i := range v.Len() {
			eachClaim(v.Index(i), name, f)
		}
	case reflect.Array:
		for i := range v.Len() {
			eachClaim(v.Index(i), fmt.Sprintf("%s[%d]", name, i), f)
		}
	case reflect.Bool:
		if v.Bool() {
			v.SetBool(false)
			f(name)
			v.SetBool(true)
		}
	case reflect.Uint32, reflect.Uint64:
		old := v.Uint()
		for set := old; set != 0; set &= set - 1 {
			v.SetUint(old &^ (1 << bits.TrailingZeros64(set)))
			f(name)
		}
		v.SetUint(old)
	default:
		panic(fmt.Sprintf("field of type %v", v.Type()))
	}
}

// eachFault calls f for each error that the tests make in sum, while sum has it:
// a bit is left out, or a result is new storage and nothing else.
func eachFault(sum *summary, f func(name string)) {
	eachClaim(reflect.ValueOf(sum).Elem(), "", f)
	for i, old := range sum.results {
		if !old.fresh && old.origin != (origin{}) {
			sum.results[i] = resultEffect{fresh: true}
			f(" results are all new")
			sum.results[i] = old
		}
	}
}

// A user solves functions again after a change of what they import.
type user struct {
	*program
	place   map[*ir.Func]int        // in order
	group   map[*ir.Func]*ir.Func   // the first of the functions that call each other
	untyped map[*ir.Func]bool       // before the analysis
	uses    map[*ir.Func][]*ir.Func // the functions whose summaries it asks for
	runs    map[*ir.Func][]*run     // of random functions
	callers map[*ir.Func][]*ir.Func // random functions that may get to a function
	changed map[*ir.Func]*summary
}

func newUser(t *testing.T, p *program) *user {
	u := &user{
		program: p, place: make(map[*ir.Func]int), untyped: make(map[*ir.Func]bool), uses: make(map[*ir.Func][]*ir.Func),
		runs: make(map[*ir.Func][]*run), callers: make(map[*ir.Func][]*ir.Func), group: make(map[*ir.Func]*ir.Func),
	}
	for i, r := range p.order {
		u.place[r.fn] = i
	}
	ir.VisitFuncsBottomUp(p.funcs, func(list []*ir.Func, recursive bool) {
		if recursive {
			for _, fn := range list {
				u.group[fn] = list[0]
			}
		}
	})
	reach := make(map[*ir.Func]map[*ir.Func]bool)
	for _, r := range p.order {
		if r.solved == nil {
			continue
		}
		g, fail := build(r.fn, p.layouts)
		if fail != nil {
			t.Fatalf("%v: %v", r.fn, fail.why)
		}
		u.untyped[r.fn] = g.Untyped
		v := u.solve(r, func(fn *ir.Func) {
			if fn != nil && !slices.Contains(u.uses[r.fn], fn) {
				u.uses[r.fn] = append(u.uses[r.fn], fn)
			}
		})
		if !samePlan(v, r.solved) {
			t.Fatalf("another analysis of %v has another result", r.fn)
		}
		all := map[*ir.Func]bool{r.fn: true}
		for _, fn := range u.uses[r.fn] {
			maps.Copy(all, reach[fn])
		}
		// A closure is created here, and it may run elsewhere.
		for _, c := range r.fn.Closures {
			maps.Copy(all, reach[c])
		}
		reach[r.fn] = all
	}
	for _, fn := range randomFunctions(p.funcs) {
		for f := range reach[fn] {
			u.callers[f] = append(u.callers[f], fn)
		}
	}
	return u
}

// solve analyzes r.fn again with the changed summaries.
func (u *user) solve(r *result, note func(*ir.Func)) *solver {
	g := *r.solved.Graph
	g.Untyped = u.untyped[r.fn]
	return solve(&g, r.solved.live, func(fn *ir.Func) (*summary, cause) {
		note(fn)
		sum, why := u.changed[fn], cause(0)
		if sum == nil {
			sum, why = u.resolve(fn)
		}
		if sum != nil && u.group[fn] != nil && u.group[fn] == u.group[r.fn] {
			// The analysis of the group did without outlines, too. See round.
			c := *sum
			c.out = nil
			sum = &c
		}
		return sum, why
	})
}

// samePlan reports whether two analyses of a function lead to the same code,
// and have the same summary.
func samePlan(v, w *solver) bool {
	for id := range v.Sites {
		if a, b := v.report(siteID(id)), w.report(siteID(id)); (a == nil) != (b == nil) || a != nil && a.String() != b.String() {
			return false
		}
		a, b := &v.facts[id], &w.facts[id]
		if a.created != b.created || a.opaque != b.opaque || !slices.Equal(a.returned, b.returned) {
			return false
		}
	}
	return reflect.DeepEqual(v.moves, w.moves) && reflect.DeepEqual(v.decisions, w.decisions) &&
		maps.Equal(v.unsure, w.unsure) && maps.Equal(v.inexact, w.inexact) && reflect.DeepEqual(v.effect, w.effect)
}

// A stepKey is an ownerKey with the site instead of the number of the object.
type stepKey struct {
	event *Event
	cell  int32
	site  siteID
	old   bool
}

// releasedSites returns the sites whose storage v has a plan for, and the steps
// of that plan.
func releasedSites(v *solver) (sites map[siteID]bool, steps map[stepKey]string) {
	sites, steps = make(map[siteID]bool), make(map[stepKey]string)
	for id := range v.Sites {
		if r := v.report(siteID(id)); r != nil && v.facts[id].created && r.class <= classBounded {
			sites[siteID(id)] = true
		}
	}
	add := func(k ownerKey, what any) {
		if info := v.info(k.obj); info.site != noSite && sites[info.site] {
			key := stepKey{k.event, k.cell, info.site, info.old}
			steps[key] += fmt.Sprintf("%T%v ", what, what)
		}
	}
	for k, to := range v.moves {
		add(k, to)
	}
	for k, d := range v.decisions {
		add(k, d)
	}
	for k, yes := range v.unsure {
		add(k, yes)
	}
	return sites, steps
}

// releasesMore reports whether the plan v may release something that the plan w
// does not release, or somewhere else.
func releasesMore(v, w *solver) bool {
	sites, steps := releasedSites(v)
	wsites, wsteps := releasedSites(w)
	for id := range sites {
		if !wsites[id] {
			return true
		}
	}
	for k, s := range steps {
		if !sameWords(wsteps[k], s) {
			return true
		}
	}
	for k := range wsteps {
		if sites[k.site] && steps[k] == "" {
			return true
		}
	}
	return false
}

func sameWords(a, b string) bool {
	x, y := strings.Fields(a), strings.Fields(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

// with returns the plans that change if sum is the summary of fn.
func (u *user) with(fn *ir.Func, sum *summary) map[*ir.Func]*solver {
	u.changed = map[*ir.Func]*summary{fn: sum}
	defer func() { u.changed = nil }()
	plans := make(map[*ir.Func]*solver)
	for _, r := range u.order {
		if !slices.ContainsFunc(u.uses[r.fn], func(f *ir.Func) bool { return u.changed[f] != nil }) {
			continue
		}
		v := u.solve(r, func(*ir.Func) {})
		if samePlan(v, r.solved) {
			continue
		}
		plans[r.fn] = v
		if !reflect.DeepEqual(v.effect, r.solved.effect) {
			u.changed[r.fn] = &v.effect
		}
	}
	return plans
}

// fails reports whether a run of a random function that may get to one of the
// functions in through finds an error in the plans that replace others.
func (u *user) fails(plans, others map[*ir.Func]*solver, through []*ir.Func, runs int) string {
	all := maps.Clone(plans)
	maps.Copy(all, others)
	defer func() {
		for _, v := range others {
			delete(trackedSites, v)
		}
		maps.DeleteFunc(confinedSites, func(k planSite, _ bool) bool { return others[k.plan.Fn] == k.plan })
	}()
	var fns []*ir.Func
	for _, fn := range through {
		fns = append(fns, u.callers[fn]...)
	}
	slices.SortFunc(fns, func(a, b *ir.Func) int { return u.place[a] - u.place[b] })
	fns = slices.Compact(fns)
	for _, fn := range fns[:min(len(fns), 60)] {
		for i := len(u.runs[fn]); i < runs; i++ {
			u.runs[fn] = append(u.runs[fn], interpret(fn, int64(i)))
		}
		for _, r := range u.runs[fn][:runs] {
			if r == nil {
				continue
			}
			c := *r
			c.choices = slices.Clone(r.choices) // the machine writes to them
			if errs, diff := replay(&c, all, map[*ir.Func]*Graph{}, new(planStats)); len(errs) != 0 {
				return fmt.Sprintf("%v, seed %d: %s", fn, r.seed, errs[0])
			} else if diff != "" {
				return fmt.Sprintf("%v, seed %d: %s", fn, r.seed, diff)
			}
		}
	}
	return ""
}

// TestImportedFaults makes errors in decoded summaries: it leaves out each bit
// that makes a summary more cautious, one at a time. Many have no effect on the
// functions that use the summary, or these release less. If others release
// more, runs should find an error. They do not always, since the few functions
// that use the summary may not be able to show it. Then TestContract may tell
// that the function itself breaks the promise. What remains is in the log. A
// summary may also be more cautious than necessary.
func TestImportedFaults(t *testing.T) {
	needSplit(t)
	p := analyze(load(t))
	plans := plansOf(t, p)
	u := newUser(t, p)
	_, broken := checkContract(t, p)
	type tally struct{ total, same, less, found, broken, open int }
	tallies := make(map[string]*tally)
	n, found := 0, 0
	try := func(fn *ir.Func, sum *summary, name string, id fault) {
		if n++; n%*faultStep != 0 {
			return
		}
		c := tallies[name]
		if c == nil {
			c = new(tally)
			tallies[name] = c
		}
		c.total++
		others := u.with(fn, sum)
		if len(others) == 0 {
			c.same++
			return
		}
		var more []*ir.Func
		for user, v := range others {
			if releasesMore(v, plans[user]) {
				more = append(more, user)
			}
		}
		err := u.fails(plans, others, slices.Collect(maps.Keys(others)), 60)
		if err == "" && len(more) != 0 {
			err = u.fails(plans, others, more, 1000)
		}
		switch {
		case err != "":
			c.found++
			found++
			t.Logf("found:%s of %v: %s", name, fn, err)
		case len(more) == 0:
			c.less++
		case broken[id]:
			c.broken++
		default:
			c.open++
			t.Logf("not found:%s of %v, which changes the releases of %v", name, fn, more)
		}
	}
	var used []*ir.Func
	for fn := range p.imports {
		if typecheck.Target.Lifetimes[fn] != "" {
			used = append(used, fn)
		}
	}
	slices.SortFunc(used, func(a, b *ir.Func) int { return strings.Compare(ir.PkgFuncName(a), ir.PkgFuncName(b)) })
	for _, fn := range used {
		sum := *p.imported(fn)
		sum.inputs, sum.results = slices.Clone(sum.inputs), slices.Clone(sum.results)
		if len(u.with(fn, &sum)) != 0 {
			t.Errorf("without an error in the summary of %v there are other plans", fn)
		}
		n := 0
		eachFault(&sum, func(name string) {
			try(fn, &sum, name, fault{local(fn), n})
			n++
		})
	}
	for _, name := range slices.Sorted(maps.Keys(tallies)) {
		t.Logf("%-32s %+v", name, *tallies[name])
	}
	if found == 0 {
		t.Error("no error found")
	}
}

// TestSplitCompiled compiles the packages one after the other, with releases on
// both sides of the calls between them, and compares the program with the
// interpreter. The runtime reports a release of something that is not
// allocated, and overwrites what is released.
func TestSplitCompiled(t *testing.T) {
	needSplit(t)
	testenv.MustHaveGoRun(t)
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("the test has a compiler for linux/amd64")
	}
	fns := load(t)
	list := randomFunctions(fns)
	const runsPerFunc = 12
	var input strings.Builder
	var want []string
	for _, fn := range list[:min(len(list), 1500)] {
		for i := range runsPerFunc {
			if r := interpret(fn, int64(i)); r != nil && !r.unordered {
				call := fmt.Sprintf("%s %d", fn.Sym().Name, i)
				fmt.Fprintf(&input, "%s x%s\n", call, r.tosses)
				want = append(want, call+" "+r.outcome)
			}
		}
	}

	driver := declsAfter(t, readFile(t, driverFile), "\npackage main\n")
	imports, driver, _ := strings.Cut(driver, "\n)\n")
	src := strings.Replace(wholeProgram(t), "import \"dep\"\n", "import \"dep\"\n"+imports+"\n)\n", 1)
	src += regexp.MustCompile(`\bG\b`).ReplaceAllString(driver, "dep.G")
	src += "var functions = map[string]any{\n"
	for _, fn := range list {
		src += fmt.Sprintf("\t%q: %s,\n", fn.Sym().Name, fn.Sym().Name)
	}
	src += "}\n"
	src = strings.Replace(src, "var coin bool\n", "", 1)
	src = coinName.ReplaceAllString(src, "toss()")
	src = strings.ReplaceAll(src, "go func() {", "later(func() {")
	src = strings.ReplaceAll(src, "}() // go", "})")
	s := newSplitter(t, src, *splitParts, "main", "run", "call", "arguments", "describer", "functions")

	std := testenv.Command(t, testenv.GoToolPath(t), "list", "-export", "-deps", "-tags=goownership.nogc,goownership.heap", "-f", "{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}",
		"bufio", "fmt", "math/rand", "os", "reflect", "slices", "strings")
	stdlib, err := std.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	const setting = "-d=lowerlifetime=2,lifetime=1"
	dir := t.TempDir()
	file, cfg, obj, exe := filepath.Join(dir, "main.go"), filepath.Join(dir, "importcfg"), filepath.Join(dir, "main.o"), filepath.Join(dir, "main.exe")
	writeFile(t, file, s.source(s.parts-1, "main"))
	writeFile(t, cfg, s.buildLibs(t, dir, setting, string(stdlib)))
	out, data := Compile(t, "-p=main", setting, "-importcfg="+cfg, file)
	logLowered(t, "main", out)
	writeFile(t, obj, string(data))
	if out, err := testenv.Command(t, testenv.GoToolPath(t), "tool", "link", "-importcfg="+cfg, "-o", exe, obj).CombinedOutput(); err != nil {
		t.Fatalf("link: %v\n%s", err, out)
	}
	cmd := testenv.Command(t, exe)
	cmd.Env = append(cmd.Environ(), "GODEBUG=clobberfree=1")
	cmd.Stdin = strings.NewReader(input.String())
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if out, err = cmd.Output(); err != nil {
		t.Fatalf("%v\n%.4000s", err, stderr.String())
	}
	got := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(got) != len(want) {
		t.Fatalf("%d results of %d calls", len(got), len(want))
	}
	bad := 0
	for i := range got {
		if got[i] != want[i] {
			if bad++; bad <= 5 {
				t.Errorf("interpreter: %s\ncompiled:    %s", want[i], got[i])
			}
		}
	}
	if bad > 5 {
		t.Errorf("%d calls differ", bad)
	}
	t.Logf("%d calls", len(want))
}
