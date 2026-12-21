// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A length bound is one-sided. In particular, a negative search result
// is valid. A caller needs a separate lower bound before slicing.
func lengthSignature(sig *types.Type, param int) bool {
	if param <= 0 || param > sig.NumParams() || sig.Recv() != nil || sig.IsVariadic() || sig.HasShape() ||
		sig.NumResults() != 1 || sig.Result(0).Type != types.Types[types.TINT] {
		return false
	}
	t := sig.Param(param - 1).Type
	return t.IsString() || view(t)
}

// A byte-string conversion preserves the byte count, including for
// malformed UTF-8. Conversions involving runes need a different proof.
func lengthArgument(call *ir.CallExpr, pkg *ir.Package) *ir.Name {
	fn := directTarget(call)
	if fn == nil || call.GoDefer || call.IsDDD || len(call.Init()) != 0 || len(call.Args) != fn.Type().NumParams() {
		return nil
	}
	i := pkg.OwnershipSummaries[fn].LengthParam
	if !lengthSignature(fn.Type(), i) {
		return nil
	}
	arg := call.Args[i-1]
	if conv, ok := arg.(*ir.ConvExpr); ok && len(conv.Init()) == 0 && (conv.Op() == ir.OBYTES2STR || conv.Op() == ir.OSTR2BYTES) {
		arg = conv.X
	}
	x, _ := arg.(*ir.Name)
	return x
}

// The first statement can save the original length before a search
// consumes its input. Never use a snapshot of an already shortened
// or replaced header as evidence about the caller's input.
func initialLength(fn *ir.Func) (snapshot, input *ir.Name) {
	as, ok := fn.Body[0].(*ir.AssignStmt)
	if !ok || as.Op() != ir.OAS || !as.Def || len(as.Init()) != 1 {
		return nil, nil
	}
	x, ok := as.X.(*ir.Name)
	d, declared := as.Init()[0].(*ir.Decl)
	size, measured := as.Y.(*ir.UnaryExpr)
	if !ok || !declared || d.Op() != ir.ODCL || d.X != x || x.Defn != as ||
		!measured || size.Op() != ir.OLEN || len(size.Init()) != 0 || !stableCountLocal(fn, x) {
		return nil, nil
	}
	p, _ := size.X.(*ir.Name)
	return x, p
}

// Meet the upper bounds from all exits. Subtracting two lengths cannot
// overflow an int, since each ranges from zero to MaxInt. The second
// length need not be measured on the original buffer.
func inferLengthResult(pkg *ir.Package, fn *ir.Func) {
	sig := fn.Type()
	if !concreteBody(fn) || fn.Sym().Linkname != "" || ir.IsIntrinsicSym(fn.Sym()) || sig.NumParams() == 0 ||
		sig.NumResults() != 1 || sig.Result(0).Type != types.Types[types.TINT] || sig.Result(0).Sym != nil {
		return
	}
	snapshot, initial := initialLength(fn)
	var root *ir.Name
	if ir.Any(fn, func(n ir.Node) bool {
		ret, ok := n.(*ir.ReturnStmt)
		if !ok {
			return n.Op() == ir.ODEFER || n.Op() == ir.OGO || n.Op() == ir.OCLOSURE || n.Op() == ir.OGOTO
		}
		if len(ret.Results) != 1 || len(ret.Init()) != 0 {
			return true
		}
		v := ret.Results[0]
		if len(v.Init()) != 0 {
			return true
		}
		if ir.IsConst(v, constant.Int) {
			return ir.Int64Val(v) > 0
		}
		var p *ir.Name
		if call, ok := v.(*ir.CallExpr); ok {
			p = lengthArgument(call, pkg)
		} else {
			if sub, ok := v.(*ir.BinaryExpr); ok && sub.Op() == ir.OSUB && len(sub.Y.Init()) == 0 &&
				(sub.Y.Op() == ir.OLEN || ir.IsConst(sub.Y, constant.Int) && ir.Int64Val(sub.Y) >= 0) {
				v = sub.X
			}
			if v == snapshot {
				p = initial
			} else if size, ok := v.(*ir.UnaryExpr); ok && size.Op() == ir.OLEN && len(size.Init()) == 0 {
				p, _ = size.X.(*ir.Name)
			}
		}
		if p == nil || p.Class != ir.PPARAM || p.Curfn != fn || p.Addrtaken() || v != snapshot && ir.Reassigned(p) || root != nil && root != p {
			return true
		}
		root = p
		return false
	}) || root == nil {
		return
	}
	for i, p := range sig.Params() {
		if p.Nname == root && lengthSignature(sig, i+1) {
			fact := pkg.OwnershipSummaries[fn]
			fact.LengthParam = i + 1
			saveSummary(pkg, fn, fact)
			return
		}
	}
}
