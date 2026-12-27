// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"internal/pkgbits"
)

// With go:linkname, a function can be declared in one package and have its body
// in another. A package that has such bodies lists them in its export data by
// linker symbol, so that callers of the declaration get the summary that
// package lifetime has made from the body.

// linkedFuncs has the functions in the lists of the imported packages.
var linkedFuncs = make(map[string]pkgReaderIndex)

// linkedFunc returns the local function with the given name if it belongs in the
// list: it has a directive and a summary. Otherwise it returns nil.
func linkedFunc(name string) *ir.Name {
	sym := types.LocalPkg.Lookup(name)
	if !base.ExportLifetime() || sym.Linkname == "" {
		return nil
	}
	if n, ok := sym.Def.(*ir.Name); ok && n.Op() == ir.ONAME && n.Class == ir.PFUNC && typecheck.Target.Lifetimes[n.Func] != "" {
		return n
	}
	return nil
}

// linkedFuncs writes the list, unless it is empty.
func (l *linker) linkedFuncs(w *pkgbits.Encoder, list []*ir.Name) {
	if len(list) == 0 {
		return
	}
	w.Len(len(list))
	for _, n := range list {
		w.String(n.Linksym().Name)
		w.Reloc(pkgbits.SectionObj, l.decls[n.Sym()])
	}
}

// readLinkedFuncs reads what linker.linkedFuncs has written.
func (r *reader) readLinkedFuncs() {
	if !base.ExportLifetime() || r.Data.Len() == 0 {
		return
	}
	for range r.Len() {
		name := r.String()
		linkedFuncs[name] = pkgReaderIndex{r.p, r.Reloc(pkgbits.SectionObj), nil, nil, nil}
	}
}

// linkLifetimes finds the summaries of the functions of the package that have no
// body here. The linker reports an error if two packages have a body for the same
// symbol, so there is no other one that the function could stand for. A summary
// counts the words of a signature and relies on their types, so both functions
// need to have the same one. The summary also replaces the promise of a
// go:noescape directive. Without releases it does no harm if a function that
// makes this promise keeps storage from the heap, as reflect.addReflectOff does.
func linkLifetimes(target *ir.Package) {
	if len(linkedFuncs) == 0 {
		return
	}
	for _, fn := range target.Funcs {
		if len(fn.Body) != 0 {
			continue
		}
		pri, ok := linkedFuncs[fn.Linksym().Name]
		if !ok {
			continue
		}
		body := pri.pr.objIdx(pri.idx, nil, nil, false).(*ir.Name)
		if types.Identical(body.Type(), fn.Type()) {
			target.Lifetimes[fn] = target.Lifetimes[body.Func]
		}
	}
}

// ReadAgain reads the bodies of the functions of the package once more, after
// the compiler has generated code for them. It puts them, with their closures,
// in place of the functions of target, whose bodies walk has replaced. Functions
// that the compiler has made itself are left out.
func ReadAgain(target *ir.Package) {
	funcs := target.Funcs
	target.Funcs = nil
	for _, fn := range funcs {
		fn.Body, fn.Dcl, fn.Closures = nil, nil, nil
		fn.SetEsc(ir.EscUnknown)
	}
	for _, fn := range funcs {
		if pri, ok := bodyReader[fn]; ok && !fn.IsClosure() {
			target.Funcs = append(target.Funcs, fn)
			pri.funcBody(fn)
		}
	}
	readBodies(target, false, nil)
	linkLifetimes(target)
}
