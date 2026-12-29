// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/objabi"
	"strings"
)

// dictionaryArg accepts static dictionary addresses and direct calls whose
// subdictionary provenance was established while reading this very call.
func (c *checker) dictionaryArg(call *ir.CallExpr, fn *ir.Func, arg ir.Node) bool {
	if !types.Identical(arg.Type(), fn.Type().Param(0).Type) || ir.Any(arg, func(n ir.Node) bool { return len(n.Init()) != 0 }) {
		return false
	}
	if proof, ok := typecheck.Target.OwnershipSubdicts[call]; ok {
		conv, ok := arg.(*ir.ConvExpr)
		return ok && conv.Op() == ir.OCONVNOP && arg == proof.Argument && call.Fun == proof.Target &&
			proof.Target.Func == fn && proof.Formal != nil && c.dictionaryBase(conv.X, proof.Slot) == proof.Formal
	}
	return staticDictionaryAddress(arg)
}

func staticDictionaryAddress(arg ir.Node) bool {
	addr, ok := arg.(*ir.AddrExpr)
	if !ok || addr.Op() != ir.OADDR || len(addr.Init()) != 0 || addr.Prealloc != nil {
		return false
	}
	sym, ok := addr.X.(*ir.Name)
	return ok && staticDictionary(sym)
}

// A runtime dictionary is also an address-taken array of scalar words.
// Its compiler-generated name cannot denote a user-declared table.
func staticDictionary(sym *ir.Name) bool {
	return sym.Class == ir.PEXTERN && strings.HasPrefix(sym.Sym().Name, objabi.GlobalDictPrefix+".")
}

// dictionaryBase recognizes one constant word of this function's hidden
// dictionary. Its caller establishes the meaning of the slot from the reader.
func (c *checker) dictionaryBase(word ir.Node, slot int64) *ir.Name {
	idx, ok := word.(*ir.IndexExpr)
	if !ok || idx.Op() != ir.OINDEX || idx.Type() != types.Types[types.TUINTPTR] ||
		!ir.IsSmallIntConst(idx.Index) || ir.Int64Val(idx.Index) != slot {
		return nil
	}
	deref, ok := idx.X.(*ir.StarExpr)
	if !ok || deref.Op() != ir.ODEREF || !deref.Implicit() {
		return nil
	}
	array := deref.Type()
	if !array.IsArray() || array.Elem() != types.Types[types.TUINTPTR] || slot < 0 || slot >= array.NumElem() {
		return nil
	}
	dict, ok := deref.X.(*ir.Name)
	if ok && dict.Curfn == c.fn && dict.Class == ir.PPARAM && !dict.IsClosureVar() &&
		dict.Sym().Name == typecheck.LocalDictName && c.fn.Type().NumParams() != 0 && c.fn.Type().Param(0).Nname == dict {
		return dict
	}
	return nil
}

// instanceWrapper recognizes a compiler-generated adapter with no
// lifetime of its own. It can only prepend the static dictionary, pass
// each parameter unchanged and return every result in order. Recheck
// that correspondence after escape analysis before trusting a transfer.
func instanceWrapper(fn *ir.Func) *ir.CallExpr {
	sig := fn.Type()
	if !fn.Wrapper() || !fn.Dupok() || fn.OClosure != nil || sig.Recv() != nil || sig.HasShape() || sig.IsVariadic() || len(fn.Body) != 1 {
		return nil
	}
	var call *ir.CallExpr
	switch sig.NumResults() {
	case 0:
		call, _ = fn.Body[0].(*ir.CallExpr)
	case 1:
		call, _ = singleReturn(fn.Body[0]).(*ir.CallExpr)
	default:
		if ret, ok := fn.Body[0].(*ir.ReturnStmt); ok {
			call, _ = returnedCall(fn, ret)
		}
	}
	if call == nil || call.Op() != ir.OCALLFUNC || call.GoDefer || call.IsDDD || call.Reshape || call.RType != nil ||
		call.DeferAt != nil || len(call.KeepAlive) != 0 || len(call.Init()) != 0 || len(call.Fun.Init()) != 0 || len(call.Args) != sig.NumParams()+1 {
		return nil
	}
	target := directTarget(call)
	if target == nil || target.Nname != call.Fun || !shapeFunction(target.Type()) || target.Type().NumParams() != len(call.Args) ||
		target.Type().NumResults() != sig.NumResults() || !(&checker{fn: fn}).dictionaryArg(call, target, call.Args[0]) {
		return nil
	}
	for i, p := range sig.Params() {
		if p.Nname != call.Args[i+1] || !types.Identical(p.Type, target.Type().Param(i+1).Type) {
			return nil
		}
	}
	if sig.NumResults() == 0 {
		if !handoffWorker(fn) || !handoffWorker(target) {
			return nil
		}
		return call
	}
	if sig.NumResults() == 1 && (!types.Identical(sig.Result(0).Type, target.Type().Result(0).Type) || !types.Identical(sig.Result(0).Type, call.Type())) {
		return nil
	}
	if cloneResult(target) && cloneSignature(sig) || ownedSliceCall(call) && sliceInstance(target) {
		return call
	}
	return nil
}
