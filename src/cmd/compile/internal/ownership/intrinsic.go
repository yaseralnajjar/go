// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Keep the declaration in the local call graph for inlining and
// escape analysis. Code generation needs no addressable entry point.
func markIntrinsic(pkg *ir.Package, fn *ir.Func) {
	if pkg.OwnershipIntrinsics == nil {
		pkg.OwnershipIntrinsics = make(map[*ir.Func]bool)
	}
	pkg.OwnershipIntrinsics[fn] = true
}

// A private mandatory intrinsic has no callable Go implementation. Its
// panic guards against a missed substitution. Keep the original ABI
// and omit both the definition and its summary. Any missed substitution
// then fails at link time.
//
// IsIntrinsicSym alone is insufficient. Some builders generate calls to
// the original function on machines without a particular instruction.
// The bool conversion always emits one OpCvtBoolToUint8 (see ssagen).
func takeIntrinsicStub(pkg *ir.Package) *ir.Func {
	if !base.Flag.Std || base.Ctxt.Pkgpath != "crypto/internal/constanttime" {
		return nil
	}
	for _, fn := range pkg.Funcs {
		if fn.Sym().Name != "boolToUint8" || fn.Sym().Pkg != types.LocalPkg {
			continue
		}
		if !ir.IsIntrinsicSym(fn.Sym()) || !boolConversionStub(fn) {
			reject(fn, "requires the compiler intrinsic for conversion from bool to uint8")
			return nil
		}
		verifyIntrinsicCalls(pkg, fn)
		if base.Errors() != 0 {
			return nil
		}
		fn.Body = nil
		markIntrinsic(pkg, fn)
		return fn
	}
	return nil
}

func boolConversionStub(fn *ir.Func) bool {
	sig := fn.Type()
	if fn.Sym().Linkname != "" || fn.Pragma != 0 || fn.OClosure != nil || fn.Wrapper() || sig.Recv() != nil || sig.HasShape() || sig.IsVariadic() ||
		sig.NumParams() != 1 || sig.Param(0).Type != types.Types[types.TBOOL] ||
		sig.NumResults() != 1 || sig.Result(0).Type != types.Types[types.TUINT8] || len(fn.Body) != 1 {
		return false
	}
	p, ok := fn.Body[0].(*ir.UnaryExpr)
	if !ok || p.Op() != ir.OPANIC || len(p.Init()) != 0 {
		return false
	}
	conv, ok := p.X.(*ir.ConvExpr)
	return ok && conv.Op() == ir.OCONVIFACE && len(conv.Init()) == 0 && len(conv.X.Init()) == 0 && ir.IsConst(conv.X, constant.String)
}

// Check both the original references and the calls left after lowering.
// An indirect call would execute the Go panic in an ordinary build.
func verifyIntrinsicCalls(pkg *ir.Package, fn *ir.Func) {
	var visit func(ir.Node, ir.Node) bool
	visit = func(n, parent ir.Node) bool {
		// Ownership mode keeps the source statement intact, so the
		// enclosed call need not carry the usual GoDefer flag.
		if stmt, ok := n.(*ir.GoDeferStmt); ok && directTarget(stmt.Call) == fn {
			reject(stmt, "compiler intrinsic requires an immediate call")
			return true
		}
		if name, ok := n.(*ir.Name); ok && (name == fn.Nname || name.Func == fn || name.Sym() == fn.Sym()) {
			if !directConversion(fn, name, parent) {
				reject(n, "compiler intrinsic requires a direct call with its original signature")
				return true
			}
		}
		return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return visit(child, n) })
	}
	for _, caller := range pkg.Funcs {
		for _, stmt := range caller.Body {
			if visit(stmt, nil) {
				return
			}
		}
	}
}

// A name can also occur in a hidden operand. The only legal reference
// is the function operand of the exact SSA conversion.
func directConversion(fn *ir.Func, name *ir.Name, parent ir.Node) bool {
	call, ok := parent.(*ir.CallExpr)
	return ok && call.Op() == ir.OCALLFUNC && call.Fun == name && name == fn.Nname && directTarget(call) == fn &&
		!call.GoDefer && call.DeferAt == nil && !call.IsDDD && call.RType == nil && len(call.KeepAlive) == 0 &&
		len(call.Args) == 1 && call.Args[0] != nil && call.Args[0].Type() == types.Types[types.TBOOL] &&
		call.Type() == types.Types[types.TUINT8] && ir.IsIntrinsicCall(call)
}

// An ownership library can require an exhaustive type switch even when
// the public signature accepts any. Check the surviving IR after type
// selection, before panic lowering. A named string keeps the diagnostic
// in the typed body across package boundaries. An ordinary panic with
// the same text must retain its normal behavior.
func checkSpecializations(pkg *ir.Package) {
	marker := types.PkgMap()["internal/ownership"]
	if marker == nil {
		return
	}
	for _, fn := range pkg.Funcs {
		ir.VisitList(fn.Body, func(n ir.Node) {
			if n.Op() != ir.OCONVIFACE {
				return
			}
			arg := n.(*ir.ConvExpr).X
			if sym := arg.Type().Sym(); sym == nil || sym.Pkg != marker || sym.Name != "Unsupported" {
				return
			}
			message := "unresolved standard library specialization"
			if ir.IsConst(arg, constant.String) {
				message = ir.StringVal(arg)
			}
			reject(arg, message)
		})
	}
}
