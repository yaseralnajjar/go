// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"slices"
	"strings"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/objabi"
)

// LocalInterfaceTemplate reports whether the unified reader can
// specialize a private function by its concrete receivers. Only the
// ownership pass can certify its uses after all bodies are available.
func LocalInterfaceTemplate(fn *ir.Func) bool {
	return concreteBody(fn) && !types.IsExported(fn.Sym().Name) && !ir.IsIntrinsicSym(fn.Sym()) && templateSignature(fn)
}

func interfaceTemplate(fn *ir.Func) bool {
	return !ir.IsIntrinsicSym(fn.Sym()) && templateSignature(fn)
}

// interfaceResults admits a result shape for specialization only. Each
// concrete body must still prove the origin and bounds of every view,
// including those returned alongside an error.
func interfaceResults(sig *types.Type) bool {
	return copyResults(sig) || errorCallSignature(sig) || sliceResultType(sig.Results()) != nil
}

func templateSignature(fn *ir.Func) bool {
	sig := fn.Type()
	if sig.Recv() != nil || sig.HasShape() ||
		fn.Sym().Linkname != "" || fn.Pragma&^ir.Noinline != 0 {
		return false
	}
	// A variadic instance has a fixed signature before the error
	// pass. The original declaration gets no error ABI of its own.
	if !interfaceResults(sig) && !(sig.IsVariadic() && statusPrefix(sig, false)) {
		return false
	}
	found := false
	if sig.IsVariadic() {
		f := sig.Param(sig.NumParams() - 1)
		if f.Sym == nil || f.Sym.IsBlank() || !templateParameter(f.Type.Elem()) {
			return false
		}
		found = true
	}
	for _, f := range sig.Params() {
		if f.Type.IsInterface() {
			if f.Sym == nil || f.Sym.IsBlank() || !templateParameter(f.Type) {
				return false
			}
			found = true
		}
	}
	return found
}

// A value method on a named scalar can return an owned string. Check
// its body as a function with an explicit scalar parameter so every
// return, including one mixing literals and fresh strings, uses the
// ordinary snapshot analysis. Leave the original method type intact.
func scalarStringMethod(fn *ir.Func) bool {
	sig := fn.Type()
	r := sig.Recv()
	if r == nil || !scalar(r.Type) || r.Type.Sym() == nil || r.Type.IsFullyInstantiated() || sig.HasShape() || sig.IsVariadic() || sig.NumParams() != 0 ||
		sig.NumResults() != 1 || sig.Result(0).Sym != nil || sig.Result(0).Type != types.Types[types.TSTRING] {
		return false
	}
	_, name := types.SplitMethSuffix(fn.Sym().Name)
	return len(name) > 1 && types.IsExported(name[1:])
}

// An optional method may take one interface argument. The body is
// specialized with an explicit receiver. The method itself gets neither
// a callable symbol nor a summary of its effects.
func methodTemplateSignature(fn *ir.Func) bool {
	if scalarStringMethod(fn) || builderMethod(fn) {
		return true
	}
	sig := fn.Type()
	r := sig.Recv()
	if r == nil || sig.HasShape() || sig.IsVariadic() || sig.NumParams() != 1 || !sig.Param(0).Type.IsInterface() ||
		!interfaceParameterType(sig.Param(0).Type) || !copyResults(sig) && !errorSignature(sig) {
		return false
	}
	t := r.Type
	if pointer(t) || borrowedRecord(t) {
		t = t.Elem()
	}
	// Classification must not depend on whether the declaring
	// package is local to the writer or the reader of the directory.
	for _, m := range sig.Param(0).Type.AllMethods() {
		if !types.IsExported(m.Sym.Name) {
			return false
		}
	}
	_, name := types.SplitMethSuffix(fn.Sym().Name)
	return len(name) > 1 && types.IsExported(name[1:]) && t.Sym() != nil && !t.IsFullyInstantiated() && (plain(t) || borrowedRecord(r.Type))
}

// StandaloneTemplate reports whether a caller can validate a
// body without information from the final executable.
func StandaloneTemplate(fn *ir.Func) bool {
	return fn != nil && (initializerMethod(fn) || interfaceFactorySignature(fn) || initializedRecordSignature(fn) || recordFactorySignature(fn) || builderMethod(fn) || scalarStringMethod(fn) || resetMethod(fn) || recordTransferSignature(fn) || linkSignature(fn))
}

// MethodTemplateBody identifies local methods whose calls need a
// specialized function with an explicit receiver.
func MethodTemplateBody(fn *ir.Func) bool {
	if initializerMethod(fn) && initializerBody(fn) != nil {
		return true
	}
	if builderMethod(fn) {
		return builderOperation(fn) != ir.OXXX
	}
	if recordAccessMethod(fn) && recordAccessBody(fn) {
		return true
	}
	if resetMethod(fn) {
		return resetBody(fn) != nil
	}
	return concreteDeclaration(fn) && methodTemplateSignature(fn) && fn.Sym().Linkname == "" && fn.Pragma&^ir.Noinline == 0 &&
		(scalarStringMethod(fn) || fn.Type().Param(0).Sym != nil && !fn.Type().Param(0).Sym.IsBlank()) && !ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OCLOSURE })
}

func markTemplate(pkg *ir.Package, fn *ir.Func) {
	if pkg.OwnershipTemplates == nil {
		pkg.OwnershipTemplates = make(map[*ir.Func]bool)
	}
	pkg.OwnershipTemplates[fn] = true
}

// LibraryInterfaceTemplate identifies calls that need a private copy
// in the defining package. Record operations have a separate pass that
// composes methods before checking field transfers. Preserve its original
// method references until then.
func LibraryInterfaceTemplate(fn *ir.Func) bool {
	if fn.Type().Recv() != nil {
		return methodTemplateSignature(fn) && !builderMethod(fn) && MethodTemplateBody(fn)
	}
	return concreteBody(fn) && interfaceTemplate(fn) &&
		!ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OCLOSURE })
}

// A library can export a typed body in place of machine
// code. No borrow facts are available for the original symbol. Only a
// private copy in the consumer can acquire a checked calling convention.
func exportInterfaceTemplates(pkg *ir.Package) {
	for _, fn := range pkg.Funcs {
		if fn.Type().Recv() != nil {
			if MethodTemplateBody(fn) {
				markTemplate(pkg, fn)
			}
			continue
		}
		if types.LocalPkg.Name != "main" && !pkg.OwnershipInstances[fn] && LibraryInterfaceTemplate(fn) {
			markTemplate(pkg, fn)
		}
	}
	if len(pkg.OwnershipTemplates) == 0 {
		return
	}
	// Enforce the restrictions on parameter uses before export, even
	// for a standalone library build with no known callers. A consumer
	// repeats these checks and must prove all concrete method effects.
	for _, fn := range pkg.Funcs {
		if !pkg.OwnershipTemplates[fn] {
			continue
		}
		if fn.Type().IsVariadic() && interfaceTemplate(fn) && argumentList(fn) == nil {
			reject(fn, "variadic interface slice may only be ranged over, measured, or forwarded unchanged")
			return
		}
		plan := interfacePlan{templates: pkg.OwnershipTemplates, formals: make(map[*ir.Name]*interfaceParam)}
		for _, f := range fn.Type().Params() {
			if templateParameter(f.Type) {
				name := f.Nname.(*ir.Name)
				plan.formals[name] = &interfaceParam{name: name}
			}
		}
		plan.findGuards(fn)
		if plan.invalid(fn, nil, nil) {
			return
		}
	}
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool {
		if !pkg.OwnershipTemplates[fn] {
			return false
		}
		fn.Body = nil
		return true
	})
}

// This extension has a distinct magic so that no reader can mistake
// a request to check a body for a certificate to call it.
const templateMagic = "GoOT"

func writeTemplate(w *bytes.Buffer, arity int) {
	w.WriteString(templateMagic)
	w.WriteByte(objabi.OwnershipVersion)
	w.Write(binary.AppendUvarint(nil, uint64(arity)))
}

func readTemplate(r *strings.Reader, arity int) (bool, error) {
	at := r.Size() - int64(r.Len())
	var magic [len(templateMagic)]byte
	if _, err := r.ReadAt(magic[:], at); err != nil || string(magic[:]) != templateMagic {
		return false, nil
	}
	r.Seek(int64(len(magic)), io.SeekCurrent)
	version, err := r.ReadByte()
	count, ok := summaryUint(r)
	if err != nil || version != objabi.OwnershipVersion || !ok || count != uint64(arity) || r.Len() != 0 {
		return false, errors.New("invalid interface template")
	}
	return true, nil
}

// A template symbol has no callable implementation. Reject residual
// references after all direct calls have been redirected, including
// references in function values and in hidden operands.
func verifyTemplates(pkg *ir.Package) {
	if len(pkg.OwnershipTemplates) == 0 {
		return
	}
	var visit func(ir.Node) bool
	visit = func(n ir.Node) bool {
		if sel, ok := n.(*ir.SelectorExpr); ok && (sel.Op() == ir.OMETHEXPR || sel.Op() == ir.ODOTMETH || sel.Op() == ir.OMETHVALUE) {
			if name := ir.MethodExprName(sel); name != nil && pkg.OwnershipTemplates[name.Func] {
				if collectionSignature(name.Func) {
					reject(n, "bind collection results to fresh locals at a direct method call")
					return true
				}
				if linkSignature(name.Func) {
					reject(n, "record projection requires a direct method call without competing effects")
					return true
				}
				if SyncMethodTemplate(pkg, name.Func) {
					reject(n, "synchronization method requires a stable receiver with a known lifetime")
					return true
				}
				reject(n, "method template requires a checked interface call")
				return true
			}
		}
		// A shared generic name points at its declaration. Report the
		// competing operands at the call site that can separate them.
		if fn := directTarget(n); fn != nil && pkg.OwnershipTemplates[fn] && (linkSignature(fn) || linkShape(fn.Type())) {
			reject(n, "bind the record projection to a local before evaluating competing effects")
			return true
		}
		if x, ok := n.(*ir.Name); ok && x.Class == ir.PFUNC && pkg.OwnershipTemplates[x.Func] {
			if ResultPathTemplate(pkg, x.Func) {
				reject(x, "select a single owned result at a direct call with a constant choice")
				return true
			}
			if CollectionTemplate(pkg, x.Func) {
				reject(x, "bind collection results to fresh locals at a direct call")
				return true
			}
			if SliceUpdateTemplate(pkg, x.Func) {
				reject(x, "slice update requires a direct assignment to its first argument or a fresh buffer")
				return true
			}
			if ContextTemplate(pkg, x.Func) {
				reject(x, "context helper requires a direct call with a checked context")
				return true
			}
			if LaunchTemplate(pkg, x.Func) {
				reject(x, "launch helper requires a synchronous call on the entry path")
				return true
			}
			if linkSignature(x.Func) || recordTransferSignature(x.Func) {
				reject(x, "record projection requires a direct call without competing effects")
				return true
			}
			reject(x, "interface template requires a direct call with known receivers")
			return true
		}
		return ir.DoChildrenWithHidden(n, visit)
	}
	for _, fn := range pkg.Funcs {
		if visit(fn) {
			return
		}
	}
}
