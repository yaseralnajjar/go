// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// A completion count has two uses. Its upper bound sizes storage, but
// only the sum of actual launches tells a waiter when it may return.
// Keep the immutable operands in launch order. Reconstruct them from
// the lifted code before shortening any borrow or recycling captures.
type completionCount struct {
	limit int64
	fixed int64
	terms []completionTerm
}

type completionTerm struct {
	trips   *ir.Name
	signals int64 // including any independently signalling descendants
}

func (c *completionCount) add(trips *ir.Name, limit, signals int64) bool {
	if limit < 1 || signals < 1 || limit > (maxTasks-c.limit)/signals {
		return false
	}
	c.limit += limit * signals
	if trips == nil {
		c.fixed += limit * signals
	} else if n := len(c.terms); n != 0 && c.terms[n-1].trips == trips {
		c.terms[n-1].signals += signals
	} else {
		c.terms = append(c.terms, completionTerm{trips, signals})
	}
	return true
}

func (c completionCount) expr(pos src.XPos) ir.Node {
	if len(c.terms) == 0 {
		return ir.NewBasicLit(pos, types.Types[types.TINT], constant.MakeInt64(c.fixed))
	}
	if len(c.terms) == 1 && c.fixed == 0 && c.terms[0].signals == 1 {
		// A range already handles negative counts and narrow integers.
		return c.terms[0].trips
	}
	n := completionSum(c.terms)
	if c.fixed != 0 {
		n = typecheck.Expr(ir.NewBinaryExpr(pos, ir.OADD, n, ir.NewInt(pos, c.fixed)))
	}
	return n
}

// Keep the sum shallow even for many independent launch loops. Clamp
// each operand before widening. A negative count must never cancel a
// different loop's signals. All intermediate values fit in maxTasks.
func completionSum(terms []completionTerm) ir.Node {
	if len(terms) > 1 {
		mid := len(terms) / 2
		a, b := completionSum(terms[:mid]), completionSum(terms[mid:])
		return typecheck.Expr(ir.NewBinaryExpr(a.Pos(), ir.OADD, a, b))
	}
	roots, size := terms[0].trips, terms[0].signals
	pos := roots.Pos()
	zero := ir.NewBasicLit(pos, roots.Type(), constant.MakeInt64(0))
	n := typecheck.Expr(ir.NewCallExpr(pos, ir.OMAX, nil, ir.Nodes{roots, zero}))
	n = typecheck.Conv(n, types.Types[types.TINT])
	if size != 1 {
		n = typecheck.Expr(ir.NewBinaryExpr(pos, ir.OMUL, n, ir.NewInt(pos, size)))
	}
	return n
}

func (c completionCount) matches(n ir.Node, waiter *ir.GoDeferStmt) bool {
	if c.limit < 1 || n == nil || len(n.Init()) != 0 {
		return false
	}
	if len(c.terms) == 0 {
		return bound(n, -1) == c.fixed
	}
	if c.fixed != 0 {
		sum := completionBinary(n, ir.OADD)
		if sum == nil || bound(sum.Y, -1) != c.fixed {
			return false
		}
		n = sum.X
	}
	return validCompletionSum(n, c.terms, waiter, c.fixed == 0)
}

func completionBinary(n ir.Node, op ir.Op) *ir.BinaryExpr {
	b, ok := n.(*ir.BinaryExpr)
	if !ok || b.Op() != op || b.Type() != types.Types[types.TINT] || b.RType != nil || len(b.Init()) != 0 ||
		b.X == nil || b.Y == nil || len(b.X.Init()) != 0 || len(b.Y.Init()) != 0 {
		return nil
	}
	return b
}

func validCompletionSum(n ir.Node, terms []completionTerm, waiter *ir.GoDeferStmt, single bool) bool {
	if len(terms) > 1 {
		sum := completionBinary(n, ir.OADD)
		mid := len(terms) / 2
		return sum != nil && validCompletionSum(sum.X, terms[:mid], waiter, false) && validCompletionSum(sum.Y, terms[mid:], waiter, false)
	}
	roots, size := terms[0].trips, terms[0].signals
	if waiter != nil {
		roots = launchParam(waiter, roots)
	}
	if roots == nil || !roots.Type().IsInteger() || len(roots.Init()) != 0 || size < 1 || size > maxTasks {
		return false
	}
	if single && size == 1 {
		return n == roots
	}
	if size != 1 {
		product := completionBinary(n, ir.OMUL)
		if product == nil || bound(product.Y, -1) != size {
			return false
		}
		n = product.X
	}
	x := n
	if conv, ok := x.(*ir.ConvExpr); ok {
		if conv.Op() != ir.OCONV && conv.Op() != ir.OCONVNOP || conv.Type() != types.Types[types.TINT] || conv.X == nil || !bareConversion(conv) {
			return false
		}
		x = conv.X
	} else if x.Type() != types.Types[types.TINT] {
		return false
	}
	clamp, ok := x.(*ir.CallExpr)
	return ok && clamp.Op() == ir.OMAX && clamp.Type() == roots.Type() && len(clamp.Init()) == 0 &&
		clamp.Fun == nil && !clamp.GoDefer && !clamp.IsDDD && !clamp.Reshape && clamp.RType == nil &&
		clamp.DeferAt == nil && len(clamp.KeepAlive) == 0 && len(clamp.Args) == 2 &&
		clamp.Args[0] == roots && bound(clamp.Args[1], -1) == 0 && len(clamp.Args[1].Init()) == 0
}
