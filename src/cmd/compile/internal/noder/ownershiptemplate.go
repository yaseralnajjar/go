// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/ownership"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Group by concrete receiver types in parameter order. At most two
// independently varying receivers keep the number of instances per
// declaration at most quadratic even if recursive calls permute them.
// Wider signatures retain one shared instance, checked as before.
type templateInstance struct {
	fn        *ir.Func
	receivers [2]templateReceiver
}

type templateReceiver struct {
	index int
	typ   *types.Type
}

func templateKey(fn *ir.Func, args ir.Nodes, bindings map[*ir.Name]*types.Type) templateInstance {
	key := templateInstance{fn: fn}
	n := 0
	for i, p := range fn.Type().Params() {
		if !p.Type.IsInterface() {
			continue
		}
		if n == len(key.receivers) || i >= len(args) {
			return templateInstance{fn: fn}
		}
		key.receivers[n] = templateReceiver{i, receiverType(args[i], bindings)}
		n++
	}
	return key
}

// instantiateOwnershipTemplates materializes each referenced instance
// once. Scanning the growing function list follows forwarding calls and
// terminates even on recursive references. Do this before ownership
// analysis so the imported code is checked exactly like local code.
func instantiateOwnershipTemplates(pkg *ir.Package) {
	// Delay local template bodies until their first call. This makes
	// forwarding independent of the source declaration order. Reuse
	// the original body for the first receiver. Subsequent receivers
	// need fresh names and declarations from the serialized IR.
	var work []*ir.Func
	local := make(map[*ir.Func]bool)
	for _, fn := range pkg.Funcs {
		if _, ok := bodyReader[fn]; ok && ownership.LocalInterfaceTemplate(fn) {
			local[fn] = true
		} else {
			work = append(work, fn)
		}
	}
	if len(local) == 0 && len(pkg.OwnershipTemplates) == 0 {
		return
	}
	copies := make(map[templateInstance]*ir.Func)
	bindings := make(map[*ir.Name]*types.Type)
	for i := 0; i < len(work); i++ {
		ir.Visit(work[i], func(v ir.Node) {
			call, ok := v.(*ir.CallExpr)
			if !ok || call.Op() != ir.OCALLFUNC {
				return
			}
			name, ok := call.Fun.(*ir.Name)
			if !ok || name.Class != ir.PFUNC {
				return
			}
			fresh, private := local[name.Func]
			if !private && !pkg.OwnershipTemplates[name.Func] {
				return
			}
			key := templateKey(name.Func, call.Args, bindings)
			if fn := copies[key]; fn != nil {
				call.Fun = fn.Nname
				return
			}
			fn := name.Func
			if fresh {
				local[fn] = false
				work = append(work, fn)
			} else {
				first := len(pkg.Funcs)
				fn = readTemplateBody(pkg, fn, len(copies))
				if fn == nil {
					base.ErrorfAt(call.Pos(), 0, "ownership: no interface template body for %v", name)
					return
				}
				work = append(work, pkg.Funcs[first:]...)
			}
			if len(fn.Body) == 0 {
				base.ErrorfAt(call.Pos(), 0, "ownership: empty interface template for %v", name)
				return
			}
			copies[key] = fn
			for _, r := range key.receivers {
				if r.typ != nil {
					bindings[fn.Type().Param(r.index).Nname.(*ir.Name)] = r.typ
				}
			}
			call.Fun = fn.Nname
		})
	}
}

// Read a fresh body instead of sharing the original function's
// locals, method selectors, or mutable parameter types.
func readTemplateBody(pkg *ir.Package, original *ir.Func, seq int) *ir.Func {
	pri, ok := bodyReaderFor(original)
	if !ok {
		return nil
	}
	sig := original.Type()
	sym := typecheck.LookupNum(".ownershipTemplate.", seq)
	pos := original.Nname.Pos()
	fn := ir.NewFunc(pos, pos, sym, types.NewSignature(nil, templateFields(sig.Params()), templateFields(sig.Results())))
	fn.Nname.Defn = fn
	fn.Pragma = ir.Noinline
	pkg.Funcs = append(pkg.Funcs, fn)
	pri.funcBody(fn)
	readBodies(pkg, false, nil)
	return fn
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

// These bindings guide code generation only. The ownership pass
// independently verifies each conversion, assignment and forwarding
// edge before changing a signature.
func receiverType(a ir.Node, bindings map[*ir.Name]*types.Type) *types.Type {
	if x, ok := a.(*ir.Name); ok {
		if t := bindings[x]; t != nil {
			return t
		}
		if as, ok := x.Defn.(*ir.AssignStmt); ok && x.Class == ir.PAUTO && as.Def && as.X == x {
			a = as.Y
		}
	}
	conv, ok := a.(*ir.ConvExpr)
	if !ok || conv.Op() != ir.OCONVIFACE {
		return nil
	}
	t := conv.X.Type()
	base := t
	if t.IsPtr() {
		base = t.Elem()
	}
	if base.Sym() == nil || base.IsInterface() || base.HasShape() || base.IsFullyInstantiated() {
		return nil
	}
	return t
}
