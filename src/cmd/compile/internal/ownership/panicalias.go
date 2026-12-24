// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Only private, uninitialized declarations in the standard library can
// name the runtime's immutable panic values. The compiler may consume an
// identity for panic, never load, modify or export the runtime storage.
func runtimePanicAlias(x *ir.Name) byte {
	if !base.Flag.Std || x.Class != ir.PEXTERN || x.Type() != types.ErrorType ||
		x.Sym().Pkg != types.LocalPkg || x.Sym().Linkname == "" || types.IsExported(x.Sym().Name) ||
		x.Defn != nil || x.Addrtaken() || x.Embed != nil {
		return faultUnknown
	}
	switch x.Sym().Linkname {
	case "runtime.divideError":
		return faultDivide
	case "runtime.overflowError":
		return faultOverflow
	}
	return faultUnknown
}

func staticPanic(n *ir.UnaryExpr) (panicOrigin, bool) {
	if n.Op() != ir.OPANIC {
		return panicOrigin{}, false
	}
	conv, ok := n.X.(*ir.ConvExpr)
	if !ok || conv.Op() != ir.OCONVIFACE || len(conv.Init()) != 0 || len(conv.X.Init()) != 0 {
		return panicOrigin{}, false
	}
	if x, ok := sentinelName(conv.X); ok {
		return panicOrigin{sentinel: x}, true
	}
	if x, ok := conv.X.(*ir.Name); ok {
		if k := runtimePanicAlias(x); k != faultUnknown {
			return panicOrigin{fault: k}, true
		}
	}
	return panicOrigin{}, false
}

// Reject every other reference, even in a hidden operand. The ordinary
// package check diagnoses any surviving alias. Only the actual panic
// operand is consumed, so an initializer remains subject to all checks.
func consumePanicAliases(pkg *ir.Package) bool {
	var aliases ir.NameSet
	for _, x := range pkg.Externs {
		if runtimePanicAlias(x) != faultUnknown {
			aliases.Add(x)
		}
	}
	if len(aliases) == 0 {
		return false
	}
	var visit func(ir.Node) bool
	visit = func(n ir.Node) bool {
		if v, ok := n.(*ir.UnaryExpr); ok {
			if src, ok := staticPanic(v); ok && src.fault != faultUnknown {
				for _, init := range v.Init() {
					visit(init)
				}
				return false
			}
		}
		if x, ok := n.(*ir.Name); ok {
			delete(aliases, x)
		}
		return ir.DoChildrenWithHidden(n, visit)
	}
	for _, fn := range pkg.Funcs {
		visit(fn)
	}
	pkg.Externs = slices.DeleteFunc(pkg.Externs, aliases.Has)
	return len(aliases) != 0
}
