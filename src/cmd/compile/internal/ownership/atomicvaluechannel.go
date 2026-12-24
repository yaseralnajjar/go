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

// Give each distinct make in a cell's closed set of channels an ordinal.
// Store, Swap and both sides of CompareAndSwap use the same numbering.
// The caller has already checked the dynamic type, including direction.
// Neither a channel address nor a pointer into a worker frame is published.
func (c *valueCell) identity(value ir.Node, x *ir.Name) ir.Node {
	i := slices.Index(c.channels, x)
	if i < 0 {
		i = len(c.channels)
		c.channels = append(c.channels, x)
	}
	return ir.NewInt(value.Pos(), int64(i+1))
}

// Each identity must denote a single creation in the entry frame. Every
// projected operation goes through the usual channel analysis, which
// checks transfers, closure, cancellation and retirement of that handle.
func (p *valuePlan) checkChannelRoots(main *ir.Func) bool {
	for _, cell := range p.order {
		for _, x := range p.cells[cell].channels {
			as, ok := x.Defn.(*ir.AssignStmt)
			if main == nil || !ok || as.X != x || !as.Def || !recordDecl(as, x) ||
				as.Y == nil || as.Y.Op() != ir.OMAKECHAN || channelLocal(main, x) != x ||
				!slices.Contains(main.Body, ir.Node(as)) || ir.Reassigned(x) {
				reject(x, "atomic.Value channel needs a single stable creation in main")
				return false
			}
			if p.handles == nil {
				p.handles = make(map[ir.Node]*valueCell)
			}
		}
	}
	return true
}

// A channel snapshot cannot be forged from a source integer. Keep its
// definition separate from the generated index until every use has been
// accounted for. The index is evaluated once, even for a blocking operation.
type channelSnapshot struct {
	cell  *valueCell
	index *ir.Name
}

type snapshotUses struct {
	fn      *ir.Func
	handles map[ir.Node]*valueCell
	aliases map[*ir.Name]channelSnapshot
	order   map[ir.Node]int
	launch  *ir.GoDeferStmt
}

// A worker must capture every possible handle at launch, even if another
// worker subsequently changes the published identity. An entry operation
// can use only channels created before the enclosing statement.
func (p *valuePlan) expandChannels(fn, main *ir.Func, launch *ir.GoDeferStmt) {
	u := snapshotUses{fn: fn, handles: p.handles, aliases: make(map[*ir.Name]channelSnapshot), order: make(map[ir.Node]int), launch: launch}
	for f := fn; f != main; f = f.ClosureParent {
		if f == nil || launch == nil {
			reject(fn, "atomic.Value channel access requires a verified launch from main")
			return
		}
	}
	for i, stmt := range main.Body {
		u.order[stmt] = i + 1
		ir.Visit(stmt, func(n ir.Node) {
			if n == launch || p.handles[n] != nil {
				u.order[n] = i + 1
			}
		})
	}

	rewriteStatements(fn, u.expand)
	// An unconsumed projection is still a channel operation. Never allow
	// its internal representation to escape to an integer context.
	ir.Visit(fn, func(n ir.Node) {
		if u.handles[n] != nil {
			reject(n, "atomic.Value channel assertion requires an operation on live entry handles")
		}
		switch v := n.(type) {
		case *ir.Name:
			if u.aliases[v].cell != nil {
				reject(v, "atomic.Value channel result requires a checked operation")
			}
		case *ir.ClosureExpr:
			for _, x := range v.Func.ClosureVars {
				if u.aliases[x.Canonical()].cell != nil {
					reject(x, "atomic.Value channel result cannot escape its frame")
				}
			}
		}
	})
	fn.Dcl = slices.DeleteFunc(fn.Dcl, func(x *ir.Name) bool { return u.aliases[x].cell != nil })
	clear(p.handles)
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
	for _, x := range c.channels {
		if i := u.order[x.Defn]; i == 0 || i >= at {
			return channelSnapshot{}
		}
	}
	// Even a unique candidate requires the actual atomic operation.
	as := ir.NewAssignStmt(n.Pos(), ir.BlankNode, n)
	b := channelSnapshot{cell: c}
	if len(c.channels) > 1 {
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
			return body(captureLocal(u.fn, b.cell.channels[lo]))
		}
		mid := (lo + hi) / 2
		pos := b.index.Pos()
		test := ir.NewBinaryExpr(pos, ir.OLE, b.index, ir.NewInt(pos, int64(mid)))
		return typecheck.Stmt(ir.NewIfStmt(pos, test, ir.Nodes{split(lo, mid)}, ir.Nodes{split(mid, hi)}))
	}
	return split(0, len(b.cell.channels))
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
		if b.cell == nil {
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
			if b := u.read(v.Y, &prefix); b.cell != nil {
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
	if b.cell == nil {
		return nil
	}
	if b.index == nil {
		op.X = captureLocal(u.fn, b.cell.channels[0])
		return append(prefix, stmt)
	}
	if dst != nil {
		if !wordValue(op.Type()) {
			reject(op, "atomic.Value channel choice needs a copyable receive result")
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
		recv := caseReceive(cc)
		if recv == nil {
			return nil
		}
		// A direct load cannot cross a timer or another effectful
		// operand. A named snapshot was evaluated at its definition.
		if i != 0 && u.handles[recv.X] != nil {
			return nil
		}
		b := u.read(recv.X, &prefix)
		if b.cell == nil {
			continue
		}
		if b.index == nil {
			recv.X = captureLocal(u.fn, b.cell.channels[0])
			if len(prefix) != 0 {
				return append(prefix, sel)
			}
			continue
		}
		for j, other := range sel.Cases {
			if other.Comm == nil {
				continue
			}
			r := caseReceive(other)
			if r == nil || !discardedReceive(r, other.Comm) || j != i && r.X.Op() != ir.ONAME && selectTimer(other) == nil {
				reject(other, "a choice of published channels requires signal cases without receive bindings")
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
						caseReceive(clause).X = ch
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
