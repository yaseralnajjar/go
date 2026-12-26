// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

import (
	"cmd/compile/internal/base"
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
		case *syntax.FuncDecl:
			if id := pw.scalarBits(n); id != nil {
				allowed[id] = true
			}
		case *syntax.CallExpr:
			// The standard library uses layout queries to specialize
			// portable algorithms. The compiler resolves these calls
			// from types, including after generic instantiation. Keep
			// checking all references in their operands independently.
			if sel, ok := syntax.Unparen(n.Fun).(*syntax.SelectorExpr); ok && base.Flag.Std {
				switch pw.info.Uses[sel.Sel] {
				case types2.Unsafe.Scope().Lookup("Sizeof"), types2.Unsafe.Scope().Lookup("Alignof"), types2.Unsafe.Scope().Lookup("Offsetof"):
					allowed[sel.Sel] = true
				}
			}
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

// scalarBits accepts a complete, single-use reinterpretation of a
// by-value parameter. Neither pointer can be named or escape the
// expression. The IR pass rechecks the types before replacing the load.
func (pw *pkgWriter) scalarBits(fn *syntax.FuncDecl) *syntax.Name {
	if fn.Recv != nil || len(fn.TParamList) != 0 || fn.Body == nil || len(fn.Body.List) != 1 ||
		len(fn.Type.ParamList) != 1 || len(fn.Type.ResultList) != 1 {
		return nil
	}
	ret, ok := fn.Body.List[0].(*syntax.ReturnStmt)
	if !ok || ret.Results == nil {
		return nil
	}
	load, ok := syntax.Unparen(ret.Results).(*syntax.Operation)
	if !ok || load.Op != syntax.Mul || load.Y != nil {
		return nil
	}
	cast, ok := syntax.Unparen(load.X).(*syntax.CallExpr)
	if !ok || !cast.Fun.GetTypeInfo().IsType() || len(cast.ArgList) != 1 {
		return nil
	}
	ptr, ok := syntax.Unparen(cast.ArgList[0]).(*syntax.CallExpr)
	if !ok || len(ptr.ArgList) != 1 {
		return nil
	}
	addr, ok := syntax.Unparen(ptr.ArgList[0]).(*syntax.Operation)
	if !ok || addr.Op != syntax.And || addr.Y != nil {
		return nil
	}
	param, ok := syntax.Unparen(addr.X).(*syntax.Name)
	if !ok || pw.info.Uses[param] == nil || pw.info.Uses[param] != pw.info.Defs[fn.Type.ParamList[0].Name] {
		return nil
	}
	from, to := param.GetTypeInfo().Type, load.GetTypeInfo().Type
	if from == types2.Typ[types2.Float32] && to == types2.Typ[types2.Uint32] ||
		from == types2.Typ[types2.Uint32] && to == types2.Typ[types2.Float32] ||
		from == types2.Typ[types2.Float64] && to == types2.Typ[types2.Uint64] ||
		from == types2.Typ[types2.Uint64] && to == types2.Typ[types2.Float64] {
		return pw.unsafePointer(ptr.Fun)
	}
	return nil
}
