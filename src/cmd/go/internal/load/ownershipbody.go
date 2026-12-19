// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package load

import (
	"bytes"
	"go/ast"
	"go/token"
)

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

// unusedOwnershipBodies only limits which dependency selectors the
// driver requests. All declarations and signatures remain visible.
// The compiler checks typed references and requires a summary for
// every retained cross-package call.
func unusedOwnershipBodies(files []*ast.File, directives map[*ast.File]bool, roots map[string]bool) map[*ast.BlockStmt]bool {
	// Group by spelling. An interface call can reach several receivers,
	// and without type information we cannot distinguish a local function
	// from a method with the same name.
	candidates := make(map[string]*ast.BlockStmt)
	// Most names have just one body. Only repeated names need a link
	// to the next declaration in the group.
	var next map[*ast.BlockStmt]*ast.BlockStmt
	for _, file := range files {
		if directives[file] {
			continue
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Type.TypeParams != nil {
				continue
			}
			name := fn.Name.Name
			if name == "init" || name == "_" || roots[name] {
				continue
			}
			if fn.Recv != nil {
				// Exported selectors can still arrive through a template in
				// another package. Instantiations can need any generic body.
				if fn.Name.IsExported() || roots["."+name] || len(fn.Recv.List) != 1 {
					continue
				}
				recv := ast.Unparen(fn.Recv.List[0].Type)
				if ptr, ok := recv.(*ast.StarExpr); ok {
					recv = ast.Unparen(ptr.X)
				}
				if _, ok := recv.(*ast.Ident); !ok {
					continue
				}
			}
			if prev := candidates[name]; prev != nil {
				if next == nil {
					next = make(map[*ast.BlockStmt]*ast.BlockStmt)
				}
				next[fn.Body] = prev
			}
			candidates[name] = fn.Body
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	unused := make(map[*ast.BlockStmt]bool, len(candidates)+len(next))
	for _, body := range candidates {
		unused[body] = true
	}
	for _, body := range next {
		unused[body] = true
	}
	// Queue a group once. Keep unused unchanged while scanning the
	// declarations so a forward reference does not visit a body twice.
	var work []*ast.BlockStmt
	visit := func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			if head := candidates[id.Name]; head != nil {
				delete(candidates, id.Name)
				work = append(work, head)
			}
		}
		return len(candidates) != 0
	}
	for _, file := range files {
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && unused[fn.Body] {
				// The declaration name is not a reference to the body.
				if fn.Recv != nil {
					ast.Inspect(fn.Recv, visit)
				}
				ast.Inspect(fn.Type, visit)
			} else {
				ast.Inspect(decl, visit)
			}
		}
	}
	for len(work) > 0 && len(candidates) > 0 {
		head := work[len(work)-1]
		work = work[:len(work)-1]
		for body := head; body != nil; body = next[body] {
			delete(unused, body)
			ast.Inspect(body, visit)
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
