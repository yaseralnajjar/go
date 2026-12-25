// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Both guarded fields and atomic.Value cells require a unique
// execution of make. The caller checks its position in the entry body.
func stableChannel(main *ir.Func, x *ir.Name) bool {
	as, ok := x.Defn.(*ir.AssignStmt)
	return ok && as.Def && as.X == x && recordDecl(as, x) && as.Y != nil && as.Y.Op() == ir.OMAKECHAN &&
		channelLocal(main, x) == x && !ir.Reassigned(x)
}

// channelChoices maps each checked identity expression to its possible
// entry handles, in publication order. The index is one-based. Only
// compiler-generated loads may supply it.
type channelChoices map[ir.Node][]*ir.Name

// A channel snapshot cannot be forged from a source integer. Keep its
// definition separate from the generated index until every use has been
// accounted for. The index is evaluated once, even for a blocking operation.
type channelSnapshot struct {
	channels []*ir.Name
	index    *ir.Name
}

type snapshotUses struct {
	fn      *ir.Func
	handles channelChoices
	aliases map[*ir.Name]channelSnapshot
	order   map[ir.Node]int
	launch  *ir.GoDeferStmt
}

// A worker must capture every possible handle at launch, even if another
// worker subsequently changes the published identity. An entry operation
// can use only channels created before the enclosing statement.
func (handles channelChoices) expand(fn, main *ir.Func, launch *ir.GoDeferStmt) {
	u := snapshotUses{fn: fn, handles: handles, aliases: make(map[*ir.Name]channelSnapshot), order: make(map[ir.Node]int), launch: launch}
	for f := fn; f != main; f = f.ClosureParent {
		if f == nil || launch == nil {
			reject(fn, "published channel access requires a verified launch from main")
			return
		}
	}
	for i, stmt := range main.Body {
		u.order[stmt] = i + 1
		ir.Visit(stmt, func(n ir.Node) {
			if n == launch || handles[n] != nil {
				u.order[n] = i + 1
			}
		})
	}

	rewriteStatements(fn, u.expand)
	// An unconsumed projection is still a channel operation. Never allow
	// its internal representation to escape to an integer context.
	anyWithHidden(fn, func(n ir.Node) bool {
		if u.handles[n] != nil {
			reject(n, "published channel identity from a field or atomic.Value requires an operation on live entry handles")
		}
		switch v := n.(type) {
		case *ir.Name:
			if u.aliases[v].channels != nil {
				reject(v, "published channel result requires a checked operation")
			}
		case *ir.ClosureExpr:
			for _, x := range v.Func.ClosureVars {
				if u.aliases[x.Canonical()].channels != nil {
					reject(x, "published channel result cannot escape its frame")
				}
			}
		}
		return false
	})
	fn.Dcl = slices.DeleteFunc(fn.Dcl, func(x *ir.Name) bool { return u.aliases[x].channels != nil })
	clear(handles)
}

func (u *snapshotUses) read(n ir.Node, prefix *ir.Nodes) channelSnapshot {
	c := u.handles[n]
	if c == nil {
		x, _ := n.(*ir.Name)
		return u.aliases[x]
	}
	at := u.order[n]
	if u.launch != nil {
		at = u.order[u.launch]
	}
	for _, x := range c {
		if i := u.order[x.Defn]; i == 0 || i >= at {
			return channelSnapshot{}
		}
	}
	// Even a unique candidate requires the original load and its synchronization.
	as := ir.NewAssignStmt(n.Pos(), ir.BlankNode, n)
	b := channelSnapshot{channels: c}
	if len(c) > 1 {
		b.index = bindOwnerSlot(u.fn, as, types.Types[types.TINT])
	}
	prefix.Append(typecheck.Stmt(as))
	delete(u.handles, n)
	return b
}

// Dispatch on the same ordinal used for equality in the guarded cell.
// Every leaf uses a real handle, so the usual channel checks see all
// possible sends and closes. The tree keeps compiler recursion logarithmic.
func (u *snapshotUses) dispatch(b channelSnapshot, body func(*ir.Name) ir.Node) ir.Node {
	var split func(int, int) ir.Node
	split = func(lo, hi int) ir.Node {
		if hi-lo == 1 {
			return body(captureLocal(u.fn, b.channels[lo]))
		}
		mid := (lo + hi) / 2
		pos := b.index.Pos()
		test := ir.NewBinaryExpr(pos, ir.OLE, b.index, ir.NewInt(pos, int64(mid)))
		return typecheck.Stmt(ir.NewIfStmt(pos, test, ir.Nodes{split(lo, mid)}, ir.Nodes{split(mid, hi)}))
	}
	return split(0, len(b.channels))
}

func (u *snapshotUses) expand(stmt ir.Node) ir.Nodes {
	var prefix ir.Nodes
	var op *ir.UnaryExpr
	var dst *ir.AssignStmt
	switch v := stmt.(type) {
	case *ir.SelectStmt:
		return u.choose(v)
	case *ir.SendStmt:
		if len(v.Init()) != 0 {
			return nil
		}
		b := u.read(v.Chan, &prefix)
		if b.channels == nil {
			return nil
		}
		if b.index != nil && v.Value.Op() != ir.ONAME && v.Value.Op() != ir.OLITERAL {
			reject(v, "sending through a choice of published channels requires a saved operand")
			return nil
		}
		return append(prefix, u.dispatch(b, func(ch *ir.Name) ir.Node {
			send := ir.Copy(v).(*ir.SendStmt)
			send.Chan = ch
			return send
		}))
	case *ir.AssignStmt:
		x, ok := v.X.(*ir.Name)
		if !ok || v.Y == nil || len(v.Init()) != 0 && !recordDecl(v, x) {
			return nil
		}
		if u.handles[v.Y] != nil && v.Def && x.Defn == v && channelLocal(u.fn, x) == x && !ir.Reassigned(x) {
			if b := u.read(v.Y, &prefix); b.channels != nil {
				u.aliases[x] = b
				return prefix
			}
		}
		op, _ = v.Y.(*ir.UnaryExpr)
		dst = v
	case *ir.UnaryExpr:
		op = v
	}
	if op == nil || len(op.Init()) != 0 || op.Op() != ir.ORECV && op.Op() != ir.OCLOSE {
		return nil
	}
	b := u.read(op.X, &prefix)
	if b.channels == nil {
		return nil
	}
	if b.index == nil {
		op.X = captureLocal(u.fn, b.channels[0])
		return append(prefix, stmt)
	}
	if dst != nil {
		if !wordValue(op.Type()) {
			reject(op, "published channel choice needs a copyable receive result")
			return nil
		}
		if dst.Def {
			dst.Y = nil
			prefix.Append(dst)
		}
	}
	return append(prefix, u.dispatch(b, func(ch *ir.Name) ir.Node {
		comm := ir.Copy(op).(*ir.UnaryExpr)
		comm.X = ch
		if dst == nil {
			return comm
		}
		return typecheck.Stmt(ir.NewAssignStmt(dst.Pos(), dst.X, comm))
	}))
}

// A send in a duplicated wait set needs an already evaluated, copyable
// value. A moved payload would require a conditional ownership join.
func choiceOperand(cc *ir.CommClause) *ir.Node {
	if send, ok := cc.Comm.(*ir.SendStmt); ok {
		if len(cc.Init()) == 0 && len(send.Init()) == 0 && wordValue(send.Value.Type()) && len(send.Value.Init()) == 0 {
			switch v := send.Value.(type) {
			case *ir.Name, *ir.BasicLit:
				return &send.Chan
			case *ir.CompLitExpr:
				if EmptyStruct(v.Type()) && v.Op() == ir.OSTRUCTLIT && len(v.List) == 0 && v.Prealloc == nil {
					return &send.Chan
				}
			}
		}
		return nil
	}
	if r := caseReceive(cc); r != nil {
		return &r.X
	}
	return nil
}

// Go evaluates the channel operands before choosing a ready case.
// Select the wait set once, preserving the order of other operations.
// For a choice of signal channels, copy only the registrations. Join
// on the winning case number before entering the original user bodies.
func (u *snapshotUses) choose(sel *ir.SelectStmt) ir.Nodes {
	if len(sel.Init()) != 0 {
		return nil
	}
	var prefix ir.Nodes
	for i, cc := range sel.Cases {
		if cc.Comm == nil {
			continue
		}
		operand := choiceOperand(cc)
		if operand == nil {
			return nil
		}
		// A direct load cannot cross a timer or another effectful
		// operand. A named snapshot was evaluated at its definition.
		if i != 0 && u.handles[*operand] != nil {
			return nil
		}
		b := u.read(*operand, &prefix)
		if b.channels == nil {
			continue
		}
		if b.index == nil {
			*operand = captureLocal(u.fn, b.channels[0])
			if len(prefix) != 0 {
				return append(prefix, sel)
			}
			continue
		}
		for j, other := range sel.Cases {
			if other.Comm == nil {
				continue
			}
			op := choiceOperand(other)
			r := caseReceive(other)
			if op == nil || r != nil && !discardedReceive(r, other.Comm) || j != i && (*op).Op() != ir.ONAME && selectTimer(other) == nil {
				reject(other, "a choice of published channels requires saved send values and discarded receives")
				return nil
			}
		}
		pos := sel.Pos()
		as := ir.NewAssignStmt(pos, nil, ir.NewInt(pos, 0))
		winner := bindOwnerSlot(u.fn, as, types.Types[types.TINT])
		prefix.Append(typecheck.Stmt(as))
		wait := u.dispatch(b, func(ch *ir.Name) ir.Node {
			wait := ir.Copy(sel).(*ir.SelectStmt)
			wait.Label = nil
			for j, arm := range sel.Cases {
				clause := ir.Copy(arm).(*ir.CommClause)
				if arm.Comm != nil {
					clause.Comm = ir.DeepCopy(src.NoXPos, arm.Comm)
					if j == i {
						*choiceOperand(clause) = ch
					}
				}
				clause.Body = ir.Nodes{typecheck.Stmt(ir.NewAssignStmt(arm.Pos(), winner, ir.NewInt(arm.Pos(), int64(j))))}
				wait.Cases[j] = clause
			}
			return wait
		})
		var cases []*ir.CaseClause
		for j, arm := range sel.Cases {
			var list ir.Nodes
			if j != len(sel.Cases)-1 {
				list = ir.Nodes{ir.NewInt(arm.Pos(), int64(j))}
			}
			cases = append(cases, ir.NewCaseStmt(arm.Pos(), list, arm.Body))
		}
		sw := ir.NewSwitchStmt(pos, winner, cases)
		sw.Label = sel.Label
		return append(prefix, wait, typecheck.Stmt(sw))
	}
	return nil
}

func caseReceive(cc *ir.CommClause) *ir.UnaryExpr {
	as, ok := cc.Comm.(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OSELRECV2 || len(as.Rhs) != 1 || len(as.Init()) != 0 || len(cc.Init()) != 0 {
		return nil
	}
	r, ok := as.Rhs[0].(*ir.UnaryExpr)
	if !ok || r.Op() != ir.ORECV || len(r.Init()) != 0 {
		return nil
	}
	return r
}
