// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A switch can be left by a break, by completing a case, or by matching
// no case. Only paths reaching the join contribute to the continuation.
type switchScope struct {
	label                    *types.Sym
	outer                    *switchScope
	loops, depth, firstOwner int
	exit                     ownerState
}

// A fallthrough belongs to the lexical end of a non-final case.
// Keep it as the last statement for walk, after the case's cleanup.
// A misplaced branch stays in the body and fails the ordinary check.
func switchBody(cases []*ir.CaseClause, i int) (ir.Nodes, *ir.BranchStmt) {
	body := cases[i].Body
	if i+1 < len(cases) && len(body) != 0 {
		if b, ok := body[len(body)-1].(*ir.BranchStmt); ok && b.Op() == ir.OFALL && b.Label == nil && len(b.Init()) == 0 {
			return body[:len(body)-1], b
		}
	}
	return body, nil
}

// A matching string case gives a byte length for its tag. The same
// length holds for the source of a direct byte-to-string conversion.
// A slice projection or a reassigned header needs a different proof.
func switchHeader(fn *ir.Func, tag ir.Node) *ir.Name {
	if tag == nil || !tag.Type().IsString() {
		return nil
	}
	if conv, ok := tag.(*ir.ConvExpr); ok && conv.Op() == ir.OBYTES2STR {
		tag = conv.X
	}
	x, ok := tag.(*ir.Name)
	if !ok || x.Curfn != fn || x.Class != ir.PAUTO && x.Class != ir.PPARAM || x.IsClosureVar() || x.Addrtaken() || ir.Reassigned(x) {
		return nil
	}
	return x
}

// Every expression on a multi-value case can select the same body.
func caseLength(list ir.Nodes) int64 {
	var length int64
	for i, v := range list {
		if v.Op() != ir.OLITERAL || !v.Type().IsString() || len(v.Init()) != 0 {
			return 0
		}
		n := int64(len(ir.StringVal(v)))
		if i == 0 || n < length {
			length = n
		}
	}
	return length
}

func (c *checker) switchStmt(n *ir.SwitchStmt) {
	if len(n.Compiled) != 0 || n.Tag != nil && n.Tag.Op() == ir.OTYPESW {
		reject(n, "expected a scalar switch")
		return
	}
	if conv, ok := n.Tag.(*ir.ConvExpr); ok && byteViewSwitch(n, conv) {
		c.byteView(n, 0, conv)
	} else if n.Tag != nil {
		c.value(n.Tag)
	}
	// Keep the original IR so walk preserves evaluation order, short
	// circuiting and the compiler's normal switch optimizations.
	hasDefault := false
	for _, clause := range n.Cases {
		if clause.Var != nil || len(clause.Init()) != 0 || len(clause.RTypes) != 0 {
			reject(clause, "unsupported switch case")
			return
		}
		for _, v := range clause.List {
			c.value(v)
		}
		hasDefault = hasDefault || len(clause.List) == 0
	}

	s := &switchScope{label: n.Label, outer: c.switchScope, loops: len(c.loops), depth: c.depth, firstOwner: len(c.heap)}
	c.switchScope = s
	if !hasDefault {
		s.exit.join(c.ownerState, s.depth)
	}
	header := switchHeader(c.fn, n.Tag)
	entry := c.ownerState
	var incoming ownerState
	for i, clause := range n.Cases {
		c.ownerState = entry.clone()
		// Direct dispatch and fallthrough both enter this body.
		mark := c.markBounds()
		// A fallthrough reaches the body without comparing the tag.
		if header != nil && incoming.live == nil {
			c.scopedLength(header, caseLength(clause.List))
		}
		c.ownerState.join(incoming, c.depth)
		incoming = ownerState{}
		body, branch := switchBody(n.Cases, i)
		clause.Body = c.block(body)
		c.restoreBounds(mark)
		if branch == nil {
			s.exit.join(c.ownerState, s.depth)
			continue
		}
		clause.Body.Append(branch)
		incoming = c.ownerState
	}
	c.switchScope = s.outer
	if s.exit.live == nil {
		c.ownerState = entry
		c.dead = true
	} else {
		c.ownerState = s.exit
	}
}
