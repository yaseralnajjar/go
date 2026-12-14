// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

func syncCell(x *ir.Name) bool {
	if x.IsClosureVar() || !mutexType(x.Type()) && !atomicType(x.Type()) {
		return false
	}
	switch x.Class {
	case ir.PAUTO:
		return !x.AutoTemp()
	case ir.PEXTERN:
		return x.Sym().Pkg == types.LocalPkg && !types.IsExported(x.Sym().Name) && x.Sym().Linkname == ""
	}
	return false
}

// Both mutexes and typed atomics require one stable address. Accept
// only a direct method on a named local or an unexported package cell.
func syncReceiver(call *ir.CallExpr) (*ir.Name, string) {
	x, sel := directSyncCall(call)
	if x == nil || !syncCell(x) {
		return nil, ""
	}
	return x, sel.Sym().Name
}

func directSyncCall(call *ir.CallExpr) (*ir.Name, *ir.SelectorExpr) {
	if call.Op() != ir.OCALLFUNC || len(call.Args) == 0 || call.GoDefer || len(call.KeepAlive) != 0 {
		return nil, nil
	}
	sel, ok := call.Fun.(*ir.SelectorExpr)
	if !ok || sel.Op() != ir.OMETHEXPR || len(sel.Init()) != 0 {
		return nil, nil
	}
	addr, ok := call.Args[0].(*ir.AddrExpr)
	if !ok || addr.Op() != ir.OADDR || len(addr.Init()) != 0 {
		return nil, nil
	}
	x, _ := addr.X.(*ir.Name)
	return x, sel
}
