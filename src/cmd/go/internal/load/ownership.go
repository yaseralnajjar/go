// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package load

import (
	"bytes"
	"go/ast"
	"go/build"
	"go/parser"
	"go/scanner"
	"go/token"
	"internal/lazytemplate"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"cmd/go/internal/cache"
	"cmd/go/internal/cfg"
	"cmd/go/internal/fsys"
	"cmd/go/internal/modload"
	"cmd/internal/objabi"
)

// ownershipImport separates the runtime's native implementations from
// their checked callers. Keep the original imports for the entire runtime
// build, including its assembly and linkname references. Resolve the
// checked package before loading dependencies so the two archives have
// distinct import paths, action IDs and initialization graphs.
func ownershipImport(parent, path string) string {
	switch path {
	case "internal/bytealg", "internal/stringslite":
		if !objabi.LookupPkgSpecial(parent).Runtime {
			return "internal/byteview/" + strings.TrimPrefix(path, "internal/")
		}
	}
	return path
}

// ownershipSources identifies the GOROOT packages with a checked source
// selection. Keep ordinary sources byte-for-byte upstream, including
// their line numbers and build constraints. A new dependency or platform
// file must not silently broaden a checked package's implementation.
func ownershipSources(path string) []string {
	switch path {
	case "bytes":
		return []string{"ownership.go", "ownership_buffer.go", "ownership_cut.go", "ownership_reader.go", "ownership_search.go", "ownership_trim.go"}
	case "encoding/binary":
		return []string{"native_endian_little.go", "ownership.go", "zownership.go"}
	case "context", "encoding/hex", "internal/ownership", "io", "io/fs", "sync", "testing", "testing/internal/testdeps":
		return []string{"ownership.go"}
	case "encoding/json":
		return []string{"ownership_encode.go", "ownership_scan.go"}
	case "errors":
		return []string{"errors.go", "ownership.go"}
	case "fmt":
		return []string{"doc.go", "ownership.go", "zownership.go"}
	case "internal/poll":
		return []string{"ownership_linux_amd64.go"}
	case "math":
		// Use upstream's portable Go implementations. The checked
		// declarations replace only the unsafe bit conversions.
		return []string{
			"abs.go", "acosh.go", "asin.go", "asinh.go", "atan.go", "atan2.go", "atanh.go", "bits.go",
			"cbrt.go", "const.go", "copysign.go", "dim.go", "dim_noasm.go", "erf.go", "erfinv.go", "exp.go",
			"exp2_noasm.go", "exp_noasm.go", "expm1.go", "floor.go", "floor_noasm.go", "fma.go", "frexp.go",
			"gamma.go", "hypot.go", "hypot_noasm.go", "j0.go", "j1.go", "jn.go", "ldexp.go", "lgamma.go",
			"log.go", "log10.go", "log1p.go", "log_stub.go", "logb.go", "mod.go", "modf.go", "nextafter.go",
			"ownership.go", "pow.go", "pow10.go", "remainder.go", "signbit.go", "sin.go", "sincos.go",
			"sinh.go", "sqrt.go", "stubs.go", "tan.go", "tanh.go", "trig_reduce.go",
		}
	case "net":
		return []string{"mac.go", "port.go", "zownership.go"}
	case "reflect":
		return []string{"zownership.go"}
	case "os":
		return []string{"ownership_linux_amd64.go"}
	case "slices":
		return []string{"iter.go", "ownership.go", "slices.go", "zownership.go", "zsortanyfunc.go"}
	case "strconv":
		return []string{"bytealg_bootstrap.go", "doc.go", "isprint.go", "ownership.go", "ownership_parse.go", "quote.go"}
	case "strings":
		return []string{"ownership.go", "ownership_builder.go", "ownership_case.go", "ownership_cut.go",
			"ownership_fold.go", "ownership_map.go", "ownership_reader.go", "ownership_search.go", "ownership_trim.go"}
	case "sync/atomic":
		return []string{"doc_64.go", "ownership.go", "pointer_ownership.go"}
	case "syscall":
		return []string{"net.go", "ownership_linux_amd64.go", "rlimit_stub.go",
			"zerrors_linux_amd64.go", "zsysnum_linux_amd64.go", "ztypes_linux_amd64.go"}
	case "time":
		return []string{"ownership_duration.go", "ownership_linux_amd64.go"}
	case "unicode":
		return []string{"casetables.go", "digit.go", "letter.go", "ownership.go", "tables.go"}
	}
	return nil
}

// Filter the directory before following imports. Let go/build apply
// normal platform constraints and overlays to the remaining files.
func ownershipStd(path string, sources []string) (*build.Package, error) {
	dir := filepath.Join(cfg.GOROOTsrc, path)
	ctxt := cfg.BuildContext
	ctxt.ReadDir = func(name string) ([]fs.FileInfo, error) {
		files, err := cfg.BuildContext.ReadDir(name)
		if err == nil && filepath.Clean(name) == dir {
			files = slices.DeleteFunc(files, func(f fs.FileInfo) bool {
				if path != "os" && path != "encoding/json" && strings.HasSuffix(f.Name(), "_test.go") {
					return false
				}
				return !slices.Contains(sources, f.Name())
			})
		}
		return files, err
	}
	return ctxt.ImportDir(dir, 0)
}

// Omit both process table calls when the build has no os dependency.
// Runtime assembler flags are part of the build action ID. A shared
// runtime can therefore serve a mix of commands, with the linker binding
// only the tables each executable actually reads.
func ownershipProcessTables(all []*Package) {
	var rt *Package
	var need bool
	for _, p := range all {
		if !p.Standard {
			continue
		}
		switch p.ImportPath {
		case "runtime":
			rt = p
		case "os":
			need = true
		}
	}
	if need && rt != nil {
		rt.Internal.Asmflags = append(slices.Clip(rt.Internal.Asmflags), "-D", "GOOWNERSHIP_OS")
	}
}

// ownershipRoots collects the union of possible uses by direct importers.
// A requested library has unknown future callers, so check its entire
// body. Its dependencies, like those of a command, are built for the
// current graph. A later client gets its own set of import roots, which
// participates in the action ID of every selected dependency.
// On incomplete input, leave every package complete.
func ownershipRoots(pkgs []*Package, checked map[*Package]bool) {
	uses := make(map[*Package]map[string]bool)
	imports := make(map[*Package]*ownershipImports)
	templates := make(templateGraph)
	// Include the runtime's own imports and escape contracts. Where a
	// bootstrap archive is possible its imports still contribute roots.
	all := PackageList(pkgs)
	explicit := make(map[*Package]bool)
	for _, p := range pkgs {
		explicit[p] = true
	}
	bootstrap, variants := ownershipBootstrap(all, checked, explicit)
	all = append(all, variants...)
	// Visit importers first, then resolve indirect method selections in
	// dependency order. A template can select a method after its package
	// has been scanned. Its body may in turn request more imports. Rescan
	// only packages where a previously unused body was requested. Each
	// such scan makes at least one additional declaration live.
	pending := make(map[*Package][]string)
	// An archive needs the union of all its importers' references.
	// Template dispatch, however, starts from the references of one
	// importer. A call made by a sibling cannot select a method on
	// a receiver supplied only by this importer.
	calls := make(map[*Package][]templateFunc)
	for first := true; ; first = false {
		advanced := false
		for _, p := range slices.Backward(all) {
			if !first && !slices.ContainsFunc(pending[p], func(name string) bool { return uses[p][name] }) {
				continue
			}
			// Record the template graph once. It includes unused declarations.
			var record templateGraph
			// Template edges stay within the checked graph. An
			// implicit importer only contributes direct roots.
			if first && checked[p] {
				record = templates
			}
			direct := make(map[*Package]map[string]bool)
			edges := &ownershipImports{bootstrap: bootstrap[p]}
			imports[p] = edges
			names, ok := ownershipPackageUses(p, explicit[p], checked, uses[p], direct, record, edges)
			if !ok {
				return
			}
			calls[p] = calls[p][:0]
			for dep, refs := range direct {
				if uses[dep] == nil {
					uses[dep] = make(map[string]bool)
				}
				maps.Copy(uses[dep], refs)
				for name := range refs {
					calls[p] = append(calls[p], templateFunc{dep, name})
				}
			}
			pending[p] = names
			advanced = true
		}
		if !advanced {
			break
		}
		for _, p := range all {
			if checked[p] {
				// All declarations are indexed by the end of the first
				// traversal. Resolve a caller only when its body set changes.
				edges := imports[p]
				if len(edges.receivers) != 0 {
					calls[p] = templates.resolveReceivers(p, edges, uses, calls[p])
					edges.receivers = nil
					edges.sources = nil
				}
				templates.retainMethods(p, calls[p], uses, edges.arguments)
			}
		}
	}
	ownershipTypeOnly(all, checked, explicit, imports)
	bootstrap.apply(checked)
	// A library can be both an explicit target and a dependency.
	// Keep its full archive even when another target imports it.
	for _, p := range pkgs {
		delete(uses, p)
	}
	for p, names := range uses {
		if !checked[p] {
			continue
		}
		var typeOnly []string
		for _, dep := range p.Internal.Imports {
			if imports[p].dead[dep] && !checked[dep] {
				typeOnly = append(typeOnly, "ownershiptypeonly "+dep.ImportPath)
			}
		}
		// Only packages that can drop declarations need signature
		// requests. A request for a body includes its signature.
		omit := len(typeOnly) != 0 || ownershipMayOmitDecls(p)
		for name := range names {
			// Selectors are shared across the caller's imports during
			// dispatch. Only declared methods can affect this archive.
			// Filter after convergence so a selector can still cross
			// an intermediate package on its way to a returned type.
			if strings.HasPrefix(name, ".") && len(p.GoFiles) != 0 {
				if _, declared := templates[templateFunc{p, name}]; !declared {
					delete(names, name)
				}
			}
			if id, sig := strings.CutPrefix(name, "@"); sig && (!omit || names[id]) {
				delete(names, name)
			}
		}
		fields := append([]string{"ownershiproots"}, slices.Sorted(maps.Keys(names))...)
		lines := append([]string{strings.Join(fields, " ")}, typeOnly...)
		p.Internal.OwnershipRoots = strings.Join(lines, "\n") + "\n"
	}
}

func ownershipSource(p *Package, file string) ([]byte, error) {
	if p.Internal.TestmainGo != nil {
		return *p.Internal.TestmainGo, nil
	}
	return fsys.ReadFile(file)
}

// ownershipPackageUses adds selectors from the current roots and
// returns the exported declarations that could become live later.
// Keep syntax for at most one package and discard it before returning.
func ownershipPackageUses(p *Package, explicit bool, checked map[*Package]bool, roots map[string]bool, uses map[*Package]map[string]bool, templates templateGraph, edges *ownershipImports) ([]string, bool) {
	if len(p.CgoFiles)+len(p.SwigFiles)+len(p.SwigCXXFiles) != 0 {
		return nil, false
	}
	deps := make(map[string]*Package)
	add := func(path string, dep *Package) {
		if checked[dep] && dep.Name != "main" && edges.bootstrap[dep] == nil {
			deps[path] = dep
			if uses[dep] == nil {
				uses[dep] = make(map[string]bool)
			}
		}
	}
	if p.Internal.TestmainGo != nil {
		// Generated imports use canonical paths and sort independently
		// of the package list, which also contains linker dependencies.
		for _, dep := range p.Internal.Imports {
			if slices.Contains(p.Imports, dep.ImportPath) {
				add(dep.ImportPath, dep)
			}
		}
	} else {
		for i, path := range p.Internal.RawImports {
			if i >= len(p.Internal.Imports) {
				return nil, false
			}
			add(path, p.Internal.Imports[i])
		}
	}
	if len(deps) == 0 && (!checked[p] || p.Name == "main") {
		return nil, true
	}
	if !checked[p] {
		return nil, implicitOwnershipUses(cache.Default(), p, deps, uses)
	}
	// A method selection can occur in a file with no import of the
	// receiver's package. Collect the names across the caller, keeping
	// them distinct from package-level identifiers. The compiler
	// resolves the receiver and validates the selected declaration.
	methods := make(map[string]bool)
	// Keep at most one package of syntax. Collect all its files
	// if local calls can affect the selected imports.
	var files []ownershipFile
	syntax := ownershipSyntax{pkg: p}
	edges.arguments = make(templateArguments)
	edges.receivers = make(map[receiverRequest]argumentSources)
	var linked map[string]bool
	prune := !explicit && roots != nil && len(deps) != 0
	for _, file := range p.mkAbs(slices.Clone(p.GoFiles)) {
		src, err := ownershipSource(p, file)
		if err != nil {
			return nil, false
		}
		mode := parser.SkipObjectResolution
		if prune && ownershipDirectives(src) {
			mode |= parser.ParseComments
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, src, mode)
		if err != nil {
			return nil, false
		}
		if !edges.init {
			edges.init = ownershipHasInit(f)
		}
		if !prune && len(files) == 0 {
			syntax.uses(p, syntax.index(f, deps), uses, methods, templates, nil, edges)
			continue
		}
		files = append(files, syntax.index(f, deps))
		if mode&parser.ParseComments != 0 {
			if bytes.Contains(src, []byte("//go:linkname")) {
				if linked == nil {
					linked = make(map[string]bool)
				}
				prune = ownershipLinknames(src, linked)
			}
			syntax.directives(f)
		}
	}
	var unused map[ast.Node]bool
	if prune {
		if len(linked) != 0 {
			roots = maps.Clone(roots)
			maps.Copy(roots, linked)
		}
		unused = syntax.unusedBodies(files, roots)
		if len(unused) != 0 {
			edges.dead = make(map[*Package]bool)
			for _, dep := range deps {
				edges.dead[dep] = true
			}
		}
	}
	var pending []string
	for _, f := range files {
		syntax.uses(p, f, uses, methods, templates, unused, edges)
		if len(unused) == 0 {
			continue
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || !fn.Name.IsExported() || !unused[fn.Body] {
				continue
			}
			key := fn.Name.Name
			if fn.Recv != nil {
				key = "." + key
				if len(fn.Recv.List) == 1 {
					if recv := receiverName(fn.Recv.List[0].Type); recv != "" {
						pending = append(pending, recv+key)
					}
				}
			}
			pending = append(pending, key)
			if unused[fn.Type] {
				pending = append(pending, "@"+key)
			}
		}
	}
	for dep := range uses {
		maps.Copy(uses[dep], methods)
		if len(edges.receivers) != 0 {
			edges.sources = append(edges.sources, dep)
		}
	}
	return pending, true
}

// An implicit importer (often runtime) shares the archive of any
// checked dependency. In files without such an import, the only
// possible references are method selections on values from other
// files. Every selector ends in a period and an identifier. Scan
// those tokens without building syntax trees for unrelated bodies.
// Leave import aliases, dot imports and shadowing to ownershipUses.
func ownershipMethodUses(file string, src []byte, deps map[string]*Package, methods map[string]bool) bool {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, src, parser.ImportsOnly|parser.SkipObjectResolution)
	if err != nil {
		return false
	}
	for _, spec := range f.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil || deps[path] != nil {
			return false
		}
	}

	var s scanner.Scanner
	s.Init(fset.AddFile(file, -1, len(src)), src, func(token.Position, string) {}, 0)
	var prev token.Token
	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			return s.ErrorCount == 0
		}
		if prev == token.PERIOD && tok == token.IDENT && token.IsExported(lit) {
			methods["."+lit] = true
		}
		prev = tok
	}
}

// A reference to an exported function is a selector on a file-local import
// name or an identifier supplied by a dot import. Overestimate shadowed
// references. Only the compiler can decide which bodies may be omitted.
func ownershipUses(p *Package, f *ast.File, deps map[string]*Package, uses map[*Package]map[string]bool, methods map[string]bool, templates templateGraph) {
	var syntax ownershipSyntax
	syntax.uses(p, syntax.index(f, deps), uses, methods, templates, nil, &ownershipImports{})
}

func (s *ownershipSyntax) uses(p *Package, f ownershipFile, uses map[*Package]map[string]bool, methods map[string]bool, templates templateGraph, unused map[ast.Node]bool, edges *ownershipImports) {
	dead, arguments := edges.dead, edges.arguments
	for _, dep := range f.required {
		delete(dead, dep)
	}
	if templates != nil {
		templates.record(p, f.File, f.names, f.dots)
	}

	// Only the compiler can prune declarations. Collect references
	// from dead bodies separately until the final import graph is known.
	request := func(dep *Package, name string, live bool) {
		if live {
			delete(dead, dep)
			uses[dep][name] = true
		} else {
			// @ requests the declaration for type checking only. A live
			// reference from any importer still requests the implementation.
			uses[dep]["@"+name] = true
		}
	}
	record := func(n ast.Node, live bool) {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if x, ok := n.X.(*ast.Ident); ok && f.names[x.Name] != nil {
				dep := f.names[x.Name]
				request(dep, n.Sel.Name, live)
				if s.qualified[n] {
					return
				}
			}
			if live && n.Sel.IsExported() {
				if source, ok := s.receivers[n]; ok && edges.receivers != nil {
					addSources(edges.receivers, receiverRequest{source, "." + n.Sel.Name}, s.inputs[n])
				} else {
					methods["."+n.Sel.Name] = true
				}
			}
		case *ast.Ident:
			if len(f.dots) != 0 && n.IsExported() {
				for _, dep := range f.dots {
					if live && arguments != nil {
						arguments[templateFunc{dep, n.Name}] = nil
					}
					request(dep, n.Name, live)
				}
			}
		}
	}
	ast.PreorderStack(f.File, nil, func(n ast.Node, stack []ast.Node) bool {
		if unused[n] {
			if len(f.names)+len(f.dots) != 0 {
				for node := range ast.Preorder(n) {
					record(node, false)
				}
			}
			return false
		}
		record(n, true)
		if arguments != nil {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if x, ok := sel.X.(*ast.Ident); ok && f.names[x.Name] != nil {
					addSources(arguments, templateFunc{f.names[x.Name], sel.Sel.Name}, s.inputs[sel])
				}
			}
		}
		return true
	})
}

// OwnershipTestOptions specifies which top-level tests to invoke.
type OwnershipTestOptions struct {
	Match    func(string) bool
	Count    int
	Verbose  bool
	List     bool
	FailFast bool
}

// SetOwnershipTestFlags checks the union of all test graphs. In particular,
// two different packages can exercise different functions in a shared
// dependency. Gather their roots before the builder computes action IDs.
func SetOwnershipTestFlags(ld *modload.Loader, pkgs []*Package) {
	setToolFlags(ld, pkgs...)
}

// Use direct calls so the compiler can prove that no test retains its T.
// Give each invocation a fresh frame and report all failures before exiting.
var ownershipTestmainTmpl = lazytemplate.New("ownership", `
// Code generated by 'go test'. DO NOT EDIT.

package main

import (
 {{if .Tests}}"testing"{{else}}_ "testing"{{end}}
 "testing/internal/testdeps"
{{if .ImportTest}}
 {{if .NeedTest}}_test{{else}}_{{end}} {{.Package.ImportPath | printf "%q"}}
{{end}}
{{if .ImportXtest}}
 {{if .NeedXtest}}_xtest{{else}}_{{end}} {{.Package.ImportPath | printf "%s_test" | printf "%q"}}
{{end}}
)

{{range $i, $test := .Tests}}
func run{{$i}}() bool {
 var t testing.T
 {{$test.Package}}.{{$test.Name}}(&t)
 return t.Failed()
}
{{end}}

func main() {
 if testdeps.HasArgs() {
  println("testing: -ownership does not support test binary arguments")
  testdeps.Fail()
  return
 }
 {{if .Ownership.List}}
 {{range .Tests}}{{if call $.Ownership.Match .Name}}
 println("{{.Name}}")
 {{end}}{{end}}
 {{else}}
 failed := false
 {{- $selected := false}}
 {{if ne .Ownership.Count 1}}for range {{.Ownership.Count}} { {{end}}
 {{range $i, $test := .Tests}}
 {{if call $.Ownership.Match $test.Name}}
 {{$selected = true}}
 {{if $.Ownership.Verbose}}println("=== RUN   {{$test.Name}}"){{end}}
 if run{{$i}}() {
  println("--- FAIL: {{$test.Name}}")
  {{if $.Ownership.FailFast}}
  println("FAIL")
  testdeps.Fail()
  return
  {{else}}
  failed = true
  {{end}}
 }{{if $.Ownership.Verbose}} else {
  println("--- PASS: {{$test.Name}}")
 }{{end}}
 {{end}}
 {{end}}
 {{if ne .Ownership.Count 1}}}{{end}}
 {{if or (not $selected) (eq .Ownership.Count 0)}}
 println("testing: warning: no tests to run")
 {{end}}
 if failed {
  println("FAIL")
  testdeps.Fail()
  return
 }
 println("PASS")
 {{end}}
}
`)
