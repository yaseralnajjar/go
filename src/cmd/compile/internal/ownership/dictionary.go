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
