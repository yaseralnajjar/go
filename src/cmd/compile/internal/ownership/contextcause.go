// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A single read must identify both the event that closed Done and its
// cause. The low bits identify Err. The remaining bits identify Cause.
// Zero means pending in both projections. Only the entry package creates
// shared signals, so the identities never cross a compilation boundary.
const (
	contextOutcomeBits = 2
	contextCanceled    = 1
	contextExpired     = 2
	defaultCancel      = contextCanceled<<contextOutcomeBits | contextCanceled
)

// Use the same equivalence classes as ordinary sentinel comparisons.
// In particular two errors.New calls with equal messages stay distinct.
func (p *contextPlan) identity(n ir.Node) (int64, bool) {
	if len(n.Init()) != 0 {
		return 0, false
	}
	if n.Op() == ir.ONIL {
		return 0, true
	}
	x, ok := sentinelName(n)
	if !ok {
		return 0, false
	}
	tag := sentinelTag(x)
	switch tag {
	case "context.Canceled":
		return contextCanceled, true
	case "context.deadlineExceededError":
		return contextExpired, true
	case "", freshErrorTag:
		return 0, false
	}
	if p.frames.causes == nil {
		p.frames.causes = make(map[string]int64)
	}
	id := p.frames.causes[tag]
	if id == 0 {
		id = int64(len(p.frames.causes)) + 3
		p.frames.causes[tag] = id
	}
	return id, true
}

// A nil or absent cause defaults to the error for the winning event.
// Never erase evaluation of a dynamic error, even for a deferred call
// or a cancellation that would have lost the race.
func (p *contextPlan) outcome(args ir.Nodes, event int64) int64 {
	id := event
	if len(args) != 0 {
		cause, ok := p.identity(args[0])
		if !ok {
			reject(args[0], "cancellation cause requires nil or an immutable error sentinel")
		}
		if cause != 0 {
			id = cause
		}
	}
	return id<<contextOutcomeBits | event
}

// Independently check that compiler-generated calls cannot claim a
// timeout from a controller or arm a timer with a manual outcome.
func validContextOutcome(n ir.Node, event int64) bool {
	if n.Type() != types.Types[types.TINT] || len(n.Init()) != 0 || !ir.IsConst(n, constant.Int) {
		return false
	}
	code := ir.Int64Val(n)
	return code>>contextOutcomeBits > 0 && code&3 == event
}

func (p *contextPlan) observation(n ir.Node) ir.Node {
	if x, ok := n.(*ir.Name); ok {
		if saved := p.snapshots[x]; saved != nil {
			return saved
		}
		return nil
	}
	if s := p.observer(n, "Err"); s != nil {
		return typecheck.Expr(ir.NewBinaryExpr(n.Pos(), ir.OAND, s.outcome(n.Pos()), ir.NewInt(n.Pos(), 3)))
	}
	if contextOperation(directTarget(n)) == "Cause" {
		c := n.(*ir.CallExpr)
		if frameOperation(c) && len(c.Fun.Init()) == 0 && len(c.Args) == 1 {
			if s := p.parent(c.Args[0]); s != nil {
				return typecheck.Expr(ir.NewBinaryExpr(n.Pos(), ir.ORSH, s.outcome(n.Pos()), ir.NewInt(n.Pos(), contextOutcomeBits)))
			}
		}
	}
	return nil
}
