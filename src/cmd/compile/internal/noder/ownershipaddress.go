// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

import (
	"cmd/compile/internal/syntax"
	"cmd/compile/internal/types2"
)

// An unsafe import can describe a layout or compare two addresses.
// Check every reference before folding, including dead code and
// generic bodies. An opaque field cannot introduce a name for the
// pointer type or grant permission to convert a pointer back to data.
func (pw *pkgWriter) checkAddressUses(file *syntax.File) bool {
	if len(pw.linknames) != 0 {
		return false
	}
	allowed := make(map[*syntax.Name]bool)
	valid := true
	syntax.Inspect(file, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.StructType:
			for _, f := range n.FieldList {
				if f.Name != nil {
					if id := pw.unsafePointer(f.Type); id != nil {
						allowed[id] = true
					}
				}
			}
		case *syntax.Operation:
			if n.Op >= syntax.Eql && n.Op <= syntax.Geq {
				x, y := pw.addressWord(n.X), pw.addressWord(n.Y)
				if x != nil && y != nil {
					allowed[x], allowed[y] = true, true
				}
			}
		case *syntax.Name:
			if obj := pw.info.Uses[n]; obj != nil && obj.Pkg() == types2.Unsafe && !allowed[n] {
				valid = false
			}
		}
		return valid
	})
	return valid && len(allowed) != 0
}

func (pw *pkgWriter) unsafePointer(x syntax.Expr) *syntax.Name {
	sel, ok := syntax.Unparen(x).(*syntax.SelectorExpr)
	if !ok || pw.info.Uses[sel.Sel] != types2.Unsafe.Scope().Lookup("Pointer") {
		return nil
	}
	return sel.Sel
}

// Only the predeclared conversion can consume the address. A
// user-defined function named uintptr could retain its argument.
func (pw *pkgWriter) addressWord(x syntax.Expr) *syntax.Name {
	word, ok := syntax.Unparen(x).(*syntax.CallExpr)
	if !ok || len(word.ArgList) != 1 {
		return nil
	}
	name, ok := syntax.Unparen(word.Fun).(*syntax.Name)
	if !ok || pw.info.Uses[name] != types2.Universe.Lookup("uintptr") {
		return nil
	}
	ptr, ok := syntax.Unparen(word.ArgList[0]).(*syntax.CallExpr)
	if !ok || len(ptr.ArgList) != 1 {
		return nil
	}
	addr, ok := syntax.Unparen(ptr.ArgList[0]).(*syntax.Operation)
	if !ok || addr.Op != syntax.And || addr.Y != nil {
		return nil
	}
	if _, ok := syntax.Unparen(addr.X).(*syntax.IndexExpr); !ok {
		return nil
	}
	return pw.unsafePointer(ptr.Fun)
}
