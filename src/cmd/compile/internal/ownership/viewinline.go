// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/inline"
	"cmd/compile/internal/ir"
)

// InlineStringViews visits direct assignments of checked leaf calls.
// The ordinary inliner reads the original unified IR. Only leaf bodies
// with no storage effects can be substituted here.
func InlineStringViews(pkg *ir.Package) {
	leaves := make(map[*ir.Func]bool)
	for _, fn := range pkg.Funcs {
		if pkg.OwnershipSummaries[fn].Result != stringViewResult || fn.Pragma&^ir.Nosplit != 0 ||
			fn.Wrapper() || fn.OClosure != nil || fn.Inl != nil || !pureViewLeaf(fn) || stringViewSource(fn) != pkg.OwnershipSummaries[fn].View.Source {
			continue
		}
		inline.CanInline(fn, nil)
		if fn.Inl != nil {
			leaves[fn] = true
		}
	}
	if len(leaves) == 0 {
		return
	}
	for _, fn := range pkg.Funcs {
		// Keep calls that supply a returned borrow visible until the
		// post-escape audit has reconstructed its source.
		if pkg.OwnershipSummaries[fn].Result == stringViewResult {
			continue
		}
		ir.WithFunc(fn, func() {
			big := inline.IsBigFunc(fn)
			ir.VisitList(fn.Body, func(n ir.Node) {
				rhs := viewCallSlot(fn, n)
				if rhs == nil {
					return
				}
				call, ok := (*rhs).(*ir.CallExpr)
				if !ok || call.NoInline || !leaves[directTarget(call)] || !synchronousCallback(call, n) ||
					len(call.Fun.Init()) != 0 || borrowedStringArg(call) == nil {
					return
				}
				start := len(fn.Dcl)
				inl := inline.TryInlineCall(fn, call, big, nil, false)
				if inl == nil {
					return
				}
				if !verifiedViewInline(fn, call, inl, fn.Dcl[start:]) {
					// The original call has no initializer to move. Keep it
					// if the reader produced a different form of the body.
					fn.Dcl = fn.Dcl[:start]
					if base.Flag.LowerM > 1 {
						base.WarnfAt(call.Pos(), "retaining checked string view call")
					}
					return
				}
				*rhs = inl
			})
		})
	}
}

// Only replace the initializer of fresh locals. Tuple results are
// first bound to temporaries by the reader. Keep the surrounding
// assignments, conversions and cleanup in their original order.
func viewCallSlot(fn *ir.Func, stmt ir.Node) *ir.Node {
	fresh := func(dst ir.Node) bool {
		x, ok := dst.(*ir.Name)
		return ok && x.Curfn == fn && x.Class == ir.PAUTO && x.Defn == stmt
	}
	switch n := stmt.(type) {
	case *ir.AssignStmt:
		if n.Def && fresh(n.X) {
			return &n.Y
		}
	case *ir.AssignListStmt:
		if !n.Def || n.Op() != ir.OAS2FUNC || len(n.Rhs) != 1 {
			return nil
		}
		for _, dst := range n.Lhs {
			if !fresh(dst) {
				return nil
			}
		}
		return &n.Rhs[0]
	}
	return nil
}

func pureViewLeaf(fn *ir.Func) bool {
	for _, p := range fn.Type().Params()[firstDataParam(fn):] {
		if p.Sym == nil || p.Sym.IsBlank() || !p.Type.IsString() && !wordScalar(p.Type) {
			return false
		}
	}
	for _, stmt := range fn.Body {
		if ir.Any(stmt, func(n ir.Node) bool {
			if len(n.Init()) != 0 {
				return true
			}
			switch n.Op() {
			case ir.ORETURN, ir.OIF, ir.OLITERAL, ir.OLEN, ir.OEQ, ir.ONE,
				ir.OLT, ir.OLE, ir.OGT, ir.OGE, ir.OANDAND, ir.OOROR, ir.ONOT, ir.OADD, ir.OSUB:
				return false
			case ir.OSLICESTR:
				return !n.(*ir.SliceExpr).Bounded()
			case ir.ONAME:
				p := n.(*ir.Name)
				return p.Class != ir.PPARAM || p.Curfn != fn || p.Addrtaken()
			}
			return true
		}) {
			return false
		}
	}
	return len(fn.Body) != 0
}
