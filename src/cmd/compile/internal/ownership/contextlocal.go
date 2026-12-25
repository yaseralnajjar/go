// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Only the current frame can observe these signals. Unlike time.After,
// a successful receive leaves the signal ready for every later reader.
// Record each handle in the creating frame so an unrecognized use or
// an attempt to move it to another frame cannot acquire a timer slot.
type contextSignals map[*ir.Func]map[*ir.Name]ir.OwnershipSignal

func (p *contextPlan) signal(recv *ir.UnaryExpr, s *cancelScope) *ir.Name {
	signals := p.frames.signals
	if signals == nil {
		signals = make(contextSignals)
		p.frames.signals = signals
	}
	if signals[p.fn] == nil {
		signals[p.fn] = make(map[*ir.Name]ir.OwnershipSignal)
	}
	x := p.fn.NewLocal(recv.Pos(), typecheck.LookupNum(".signal", len(p.fn.Dcl)), recv.X.Type())
	signals[p.fn][x] = ir.OwnershipSignal{Deadline: s.when, Gate: s.source}
	return x
}

// The deadline used by the scheduler is distinct from the Time returned
// by Deadline. Copy the earlier pending instant, including an already
// canceled parent, without restarting the parent's clock. A child has
// its own mutable pair, so stopping it cannot affect its siblings.
func (p *contextPlan) arm(s *cancelScope, pos src.XPos, deadline, inherited ir.Node, body *ir.Nodes) {
	save := func(value ir.Node) *ir.Name {
		as := ir.NewAssignStmt(pos, nil, value)
		x := bindOwnerSlot(p.fn, as, value.Type())
		body.Append(typecheck.Stmt(as))
		return x
	}
	var outcome ir.Node = ir.NewZero(pos, types.Types[types.TINT])
	when := timerOff(pos)
	parent := s.parent
	if parent.when != nil {
		outcome, when = parent.local, parent.when
	}
	if deadline != nil {
		when = deadline
		outcome = typecheck.DefaultLit(ir.NewInt(pos, s.expiry), types.Types[types.TINT])
	}
	s.local = save(outcome)
	s.when = save(when)
	if deadline != nil && (parent.when != nil || s.source != nil) {
		// The shared parent owns an inherited timer. A closed parent
		// also wins at construction, even for an expired child.
		useParent := inherited
		tick := timerOff(pos)
		var inheritedOutcome ir.Node = ir.NewZero(pos, types.Types[types.TINT])
		if parent.when != nil {
			tick = parent.when
			inheritedOutcome = parent.local
			// Zero denotes a settled parent, even when the new deadline
			// is itself already expired and its tick is also zero.
			earlier := ir.NewBinaryExpr(pos, ir.OLE, tick, s.when)
			useParent = ir.NewLogicalExpr(pos, ir.OOROR, useParent, earlier)
		}
		if s.source != nil {
			cause := signalCall(pos, "ownershipSignalCause", s.source)
			closed := ir.NewBinaryExpr(pos, ir.ONE, cause, ir.NewInt(pos, 0))
			useParent = ir.NewLogicalExpr(pos, ir.OOROR, closed, useParent)
		}
		inherit := ir.Nodes{
			ir.NewAssignStmt(pos, s.when, tick),
			ir.NewAssignStmt(pos, s.local, inheritedOutcome),
		}
		body.Append(typecheck.Stmt(ir.NewIfStmt(pos, useParent, inherit, nil)))
	}
	if parent.when != nil {
		parent.children = append(parent.children, s)
	}
}

// All live descendants observe one cancellation instant. A previously
// canceled scope has a zero deadline. An expired scope retains its
// original deadline. Neither can win the strict comparison again.
func (p *contextPlan) cancel(pos src.XPos, root *cancelScope, at contextSite, outcome int64) ir.Node {
	if !root.birth.live(at) {
		reject(root.when, "cancellation must follow its declaration in the same scope")
		return typecheck.Stmt(ir.NewBlockStmt(pos, nil))
	}
	now := typecheck.TempAt(pos, p.fn, types.Types[types.TUINT64])
	read := typecheck.Call(pos, typecheck.LookupRuntime("ownershipDeadline"), ir.Nodes{ir.NewInt(pos, 0)}, false)
	body := ir.Nodes{timerStore(pos, now, read)}
	for work := []*cancelScope{root}; len(work) != 0; {
		s := work[0]
		work = work[1:]
		for _, child := range s.children {
			if child.birth.live(at) {
				work = append(work, child)
			}
		}
		pending := ir.NewBinaryExpr(pos, ir.OLT, now, s.when)
		stop := ir.Nodes{
			ir.NewAssignStmt(pos, s.local, ir.NewInt(pos, outcome)),
			ir.NewAssignStmt(pos, s.when, ir.NewZero(pos, s.when.Type())),
		}
		body.Append(typecheck.Stmt(ir.NewIfStmt(pos, pending, stop, nil)))
	}
	if root.source != nil {
		// Join any parallel batch before taking the cancellation tick.
		// A closed ancestor already settled the entire subtree.
		cause := signalCall(pos, "ownershipSignalCause", root.source)
		live := ir.NewBinaryExpr(pos, ir.OEQ, cause, ir.NewInt(pos, 0))
		return typecheck.Stmt(ir.NewIfStmt(pos, live, body, nil))
	}
	return typecheck.Stmt(ir.NewBlockStmt(pos, body))
}

// These clock operations carry only values. Check their complete
// signatures again during the independent frame audit.
func clockCall(call *ir.CallExpr, name string) bool {
	switch name {
	case "ownershipDeadline":
		return plainRuntimeCall(call, name, 1) && call.Args[0].Type() == types.Types[types.TINT64] && call.Type() == types.Types[types.TUINT64]
	case "ownershipLocalCause":
		return plainRuntimeCall(call, name, 2) && call.Args[0].Type() == types.Types[types.TUINT64] &&
			call.Args[1].Type() == types.Types[types.TINT] && call.Type() == types.Types[types.TINT]
	}
	return false
}
