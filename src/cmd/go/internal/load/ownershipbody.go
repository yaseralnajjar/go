// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package load

import (
	"bytes"
	"go/ast"
	"go/token"
	"strconv"
	"strings"
)

// File selection has already evaluated build constraints. Only a
// remaining directive can affect how the compiler treats declarations.
func ownershipDirectives(src []byte) bool {
	for {
		_, rest, found := bytes.Cut(src, []byte("//go:"))
		if !found {
			return false
		}
		if !bytes.HasPrefix(rest, []byte("build ")) && !bytes.HasPrefix(rest, []byte("build\t")) {
			return true
		}
		src = rest
	}
}

// A linkname directive can name a declaration in a different file.
// Mirror noder's two directive forms. On ambiguous input keep the whole
// package. Never change the import roots passed to the compiler.
func ownershipLinknames(src []byte, linked map[string]bool) bool {
	for line := range bytes.Lines(src) {
		if !bytes.Contains(line, []byte("//go:linkname")) {
			continue
		}
		fields := bytes.Fields(line)
		if len(fields) < 2 || len(fields) > 3 {
			return false
		}
		switch string(fields[0]) {
		case "//go:linkname", "//go:linknamestd":
		default:
			return false
		}
		name := string(fields[1])
		if !token.IsIdentifier(name) {
			return false
		}
		linked[name] = true
	}
	return true
}

// The body walk and import walk must agree about which selectors
// denote package members. Index them before following local references.
type ownershipSyntax struct {
	pkg       *Package
	qualified map[*ast.SelectorExpr]bool
	receivers map[*ast.SelectorExpr]templateFunc
	inputs    map[*ast.SelectorExpr]argumentSources
	protected map[*ast.FuncDecl]bool
}

type ownershipFile struct {
	*ast.File
	names          map[string]*Package
	dots, required []*Package
}

func (s *ownershipSyntax) index(f *ast.File, deps map[string]*Package) ownershipFile {
	file := ownershipFile{File: f}
	for _, spec := range f.Imports {
		path, _ := strconv.Unquote(spec.Path.Value)
		dep := deps[path]
		if dep == nil {
			continue
		}
		name := dep.Name
		if spec.Name != nil {
			name = spec.Name.Name
		}
		switch name {
		case "_", ".":
			file.required = append(file.required, dep)
			if name == "." {
				file.dots = append(file.dots, dep)
			}
		default:
			if file.names == nil {
				file.names = make(map[string]*Package)
			}
			file.names[name] = dep
		}
	}
	if len(file.names) == 0 && (s.pkg == nil || len(deps) == 0) {
		return file
	}

	// Treat an identifier outside a selector as possible shadowing.
	// This can affect any selector in the same declaration but cannot
	// affect a sibling. Ambiguous selectors keep both candidates.
	var selectors, methods []*ast.SelectorExpr
	var calls []*ast.CallExpr
	bindings := make(receiverBindings)
	counts := make(map[string]int)
	shadow := make(map[string]bool)
	for _, d := range f.Decls {
		selectors = selectors[:0]
		clear(shadow)
		clear(bindings)
		clear(counts)
		methods = methods[:0]
		calls = calls[:0]
		ast.PreorderStack(d, nil, func(n ast.Node, stack []ast.Node) bool {
			bindings.record(n, stack)
			switch x := n.(type) {
			case *ast.CallExpr:
				if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.IsExported() {
					calls = append(calls, x)
				}
			case *ast.SelectorExpr:
				if x.Sel.IsExported() {
					methods = append(methods, x)
				}
				if id, ok := x.X.(*ast.Ident); ok && file.names[id.Name] != nil {
					selectors = append(selectors, x)
				}
			case *ast.Ident:
				counts[x.Name]++
				if _, sel := stack[len(stack)-1].(*ast.SelectorExpr); !sel && file.names[x.Name] != nil {
					shadow[x.Name] = true
				}
			}
			return true
		})
		for _, sel := range selectors {
			if shadow[sel.X.(*ast.Ident).Name] {
				continue
			}
			if s.qualified == nil {
				s.qualified = make(map[*ast.SelectorExpr]bool)
			}
			s.qualified[sel] = true
		}
		for _, sel := range methods {
			if !s.qualified[sel] {
				if source := s.source(file, bindings, sel.X); source.pkg != nil {
					if s.receivers == nil {
						s.receivers = make(map[*ast.SelectorExpr]templateFunc)
					}
					s.receivers[sel] = source
				}
			}
		}
		for _, call := range calls {
			s.callSources(file, bindings, counts, call)
		}
	}
	return file
}

// A pragma can be separated from its declaration by blank lines.
// Use token positions, independent of documentation and line directives.
// Cross-file linknames are accounted for separately in the root set.
func (s *ownershipSyntax) directives(f *ast.File) {
	decls := f.Decls
	for _, group := range f.Comments {
		for len(decls) > 0 && decls[0].End() <= group.Pos() {
			decls = decls[1:]
		}
		if len(decls) == 0 {
			return
		}
		fn, ok := decls[0].(*ast.FuncDecl)
		if !ok {
			continue
		}
		for _, c := range group.List {
			if strings.HasPrefix(c.Text, "//go:") {
				if s.protected == nil {
					s.protected = make(map[*ast.FuncDecl]bool)
				}
				s.protected[fn] = true
				break
			}
		}
	}
}

// unusedBodies identifies syntax that needs type checking but
// does not contribute executable dependencies. Bodies and signatures
// have separate uses. Always keep method signatures, and keep a free
// function's signature if any importer needs its declaration. The
// compiler rechecks every removal against the typed package.
func (s *ownershipSyntax) unusedBodies(files []ownershipFile, roots map[string]bool) map[ast.Node]bool {
	// A bare name refers to a package function. A selector can reach
	// methods on several receiver types, but never a package function
	// declared in this package. Keep those namespaces distinct.
	candidates := make(map[string]*ast.FuncDecl)
	// Most names have just one body. Only repeated names need a link
	// to the next declaration in the group.
	var next map[*ast.FuncDecl]*ast.FuncDecl
	private := make(map[string]*ast.InterfaceType)
	for _, file := range files {
		for _, decl := range file.Decls {
			if group, ok := decl.(*ast.GenDecl); ok && group.Tok == token.TYPE {
				for _, spec := range group.Specs {
					t := spec.(*ast.TypeSpec)
					if it, ok := t.Type.(*ast.InterfaceType); ok && !t.Name.IsExported() && t.Name.Name != "_" {
						private[t.Name.Name] = it
					}
				}
				continue
			}
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || s.protected[fn] {
				continue
			}
			name := fn.Name.Name
			if name == "init" || name == "_" {
				continue
			}
			if fn.Recv != nil {
				// Error can be required implicitly by a conversion to error.
				// Keep methods on generic receivers for later instantiation.
				if name == "Error" || len(fn.Recv.List) != 1 {
					continue
				}
				recv := ast.Unparen(fn.Recv.List[0].Type)
				if ptr, ok := recv.(*ast.StarExpr); ok {
					recv = ast.Unparen(ptr.X)
				}
				if _, ok := recv.(*ast.Ident); !ok {
					continue
				}
				name = "." + name
				if recv := receiverName(recv); recv != "" && roots[recv+name] {
					continue
				}
			}
			// An importer can instantiate a generic function while
			// type-checking an otherwise unused declaration. Match
			// noder.selectOwnershipDecls: a signature request for
			// such a function still needs its complete body.
			if roots[name] || fn.Type.TypeParams != nil && roots["@"+name] {
				continue
			}
			if prev := candidates[name]; prev != nil {
				if next == nil {
					next = make(map[*ast.FuncDecl]*ast.FuncDecl)
				}
				next[fn] = prev
			}
			candidates[name] = fn
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	unused := make(map[ast.Node]bool, len(candidates)+len(next))
	for _, head := range candidates {
		for fn := head; fn != nil; fn = next[fn] {
			unused[fn.Body] = true
			if fn.Recv == nil && !roots["@"+fn.Name.Name] {
				unused[fn.Type] = true
			}
		}
	}
	// Queue a group once. Keep unused unchanged while scanning the
	// declarations so a forward reference does not visit a body twice.
	var work []*ast.FuncDecl
	keep := func(name string) {
		if head := candidates[name]; head != nil {
			delete(candidates, name)
			work = append(work, head)
		}
	}
	// A conversion to an interface may require methods without a
	// selector. Delay this step for a private interface until its name
	// occurs in a retained declaration, keeping the signature intact.
	keepMethods := func(it *ast.InterfaceType) {
		for _, field := range it.Methods.List {
			for _, id := range field.Names {
				keep("." + id.Name)
			}
		}
	}
	visit := func(n ast.Node) {
		ast.PreorderStack(n, nil, func(n ast.Node, stack []ast.Node) bool {
			switch n := n.(type) {
			case *ast.SelectorExpr:
				return !s.qualified[n]
			case *ast.Ident:
				// A selector's operand can itself be a package name,
				// variable, function or nested selector.
				if len(stack) != 0 {
					switch parent := stack[len(stack)-1].(type) {
					case *ast.TypeSpec:
						if parent.Name == n {
							return false
						}
					case *ast.SelectorExpr:
						if parent.Sel == n {
							keep("." + n.Name)
							return false
						}
					case *ast.Field:
						if parent.Type != n {
							return false
						}
					}
				}
				keep(n.Name)
				if it := private[n.Name]; it != nil {
					delete(private, n.Name)
					keepMethods(it)
				}
			case *ast.InterfaceType:
				if len(stack) != 0 {
					if d, ok := stack[len(stack)-1].(*ast.TypeSpec); ok && private[d.Name.Name] == n {
						return true
					}
				}
				keepMethods(n)
			}
			return len(candidates) != 0
		})
	}
	for _, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				visit(decl)
				continue
			}
			// The declaration name is not a reference to a body.
			if fn.Recv != nil {
				visit(fn.Recv)
			}
			if !unused[fn.Type] {
				visit(fn.Type)
			}
			if fn.Body != nil && !unused[fn.Body] {
				visit(fn.Body)
			}
		}
	}
	for len(work) > 0 && len(candidates) > 0 {
		head := work[len(work)-1]
		work = work[:len(work)-1]
		for fn := head; fn != nil; fn = next[fn] {
			if unused[fn.Type] {
				delete(unused, fn.Type)
				visit(fn.Type)
			}
			delete(unused, fn.Body)
			visit(fn.Body)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	return unused
}

// The importer is type checked in full, even where no code will be
// emitted. Most dependencies export every signature. When noder can
// remove an import (see selectOwnershipDecls), it can also omit whole
// functions. Keep names used only for type checking in those packages.
func ownershipMayOmitDecls(p *Package) bool {
	for _, path := range p.Internal.RawImports {
		if path == "unsafe" || p.Standard && (path == "runtime" || path == "internal/race") {
			return true
		}
	}
	return false
}
