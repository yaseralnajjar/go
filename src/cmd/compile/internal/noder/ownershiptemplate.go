// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A template with a single interface argument can have one private
// body per concrete receiver. The zero receiver groups unresolved calls.
type templateInstance struct {
	fn       *ir.Func
	receiver *types.Type
}

// instantiateOwnershipTemplates materializes each referenced instance
// once. Scanning the growing function list follows forwarding calls and
// terminates even on recursive references. Do this before ownership
// analysis so the imported code is checked exactly like local code.
func instantiateOwnershipTemplates(pkg *ir.Package) {
	copies := make(map[templateInstance]*ir.Func)
	bindings := make(map[*ir.Name]*types.Type)
	for i := 0; i < len(pkg.Funcs); i++ {
		ir.Visit(pkg.Funcs[i], func(v ir.Node) {
			call, ok := v.(*ir.CallExpr)
			if !ok || call.Op() != ir.OCALLFUNC {
				return
			}
			name, ok := call.Fun.(*ir.Name)
			if !ok || name.Class != ir.PFUNC || !pkg.OwnershipTemplates[name.Func] {
				return
			}
			index, receiver := templateReceiver(call, bindings)
			key := templateInstance{name.Func, receiver}
			fn := copies[key]
			if fn == nil {
				pri, ok := bodyReaderFor(name.Func)
				if !ok {
					base.ErrorfAt(call.Pos(), 0, "ownership: no interface template body for %v", name)
					return
				}
				sig := name.Type()
				sym := typecheck.LookupNum(".ownershipTemplate.", len(copies))
				fn = ir.NewFunc(name.Pos(), name.Pos(), sym, types.NewSignature(nil, templateFields(sig.Params()), templateFields(sig.Results())))
				fn.Nname.Defn = fn
				fn.Pragma = ir.Noinline
				copies[key] = fn
				pkg.Funcs = append(pkg.Funcs, fn)
				pri.funcBody(fn)
				readBodies(pkg, false, nil)
				if receiver != nil {
					bindings[fn.Type().Param(index).Nname.(*ir.Name)] = receiver
				}
				if len(fn.Body) == 0 {
					base.ErrorfAt(call.Pos(), 0, "ownership: empty interface template for %v", name)
				}
			}
			call.Fun = fn.Nname
		})
	}
}

// DeclareParams populates Nname on the fields. Keep the original
// imported signature independent of the local calling convention.
func templateFields(fields []*types.Field) []*types.Field {
	out := make([]*types.Field, len(fields))
	for i, f := range fields {
		out[i] = types.NewField(f.Pos, f.Sym, f.Type)
	}
	return out
}

// templateReceiver groups calls for code generation only. The ownership
// pass independently verifies every source, assignment and forwarding
// edge before it edits any signature. Restricting the key to a single
// concrete type bounds the number of copies even on recursive paths.
func templateReceiver(call *ir.CallExpr, bindings map[*ir.Name]*types.Type) (int, *types.Type) {
	index := -1
	for i, p := range call.Fun.Type().Params() {
		if p.Type.IsInterface() {
			if index != -1 {
				return -1, nil
			}
			index = i
		}
	}
	if index < 0 || index >= len(call.Args) {
		return -1, nil
	}
	a := call.Args[index]
	if x, ok := a.(*ir.Name); ok {
		if t := bindings[x]; t != nil {
			return index, t
		}
		if as, ok := x.Defn.(*ir.AssignStmt); ok && x.Class == ir.PAUTO && as.Def && as.X == x {
			a = as.Y
		}
	}
	conv, ok := a.(*ir.ConvExpr)
	if !ok || conv.Op() != ir.OCONVIFACE {
		return -1, nil
	}
	t := conv.X.Type()
	base := t
	if t.IsPtr() {
		base = t.Elem()
	}
	if base.Sym() == nil || base.IsInterface() || base.HasShape() || base.IsFullyInstantiated() {
		return -1, nil
	}
	return index, t
}
