// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"maps"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A switch can be left by a break, by completing a case, or by matching
// no case. Only paths reaching the join contribute to the continuation.
type switchScope struct {
	label                    *types.Sym
	outer                    *switchScope
	loops, depth, firstOwner int
	live                     map[*ir.Name]int
	pinned                   map[*ir.Name]bool
}

func (s *switchScope) join(c *checker) {
	if c.dead {
		return
	}
	if s.live == nil {
		s.live = maps.Clone(c.live)
		// A break can leave more than one block. None of their locals
		// are visible after the switch.
		for p, depth := range s.live {
			if depth > s.depth {
				delete(s.live, p)
			}
		}
	} else {
		for p := range s.live {
			if c.live[p] == 0 {
				delete(s.live, p)
			}
		}
	}
	if s.pinned == nil {
		s.pinned = maps.Clone(c.pinned)
	} else {
		maps.Copy(s.pinned, c.pinned)
	}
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

func (c *checker) switchStmt(n *ir.SwitchStmt) {
	if len(n.Compiled) != 0 || n.Tag != nil && n.Tag.Op() == ir.OTYPESW {
		reject(n, "expected a scalar switch")
		return
	}
	if n.Tag != nil {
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
		s.join(c)
	}
	live, pinned, dead := c.live, c.pinned, c.dead
	var incoming *switchScope
	for i, clause := range n.Cases {
		c.live, c.pinned, c.dead = maps.Clone(live), maps.Clone(pinned), dead
		if incoming != nil {
			// Direct dispatch and fallthrough both enter this body.
			// Intersect live owners and retain either path's loans.
			incoming.join(c)
			c.live, c.pinned = incoming.live, incoming.pinned
			incoming = nil
		}
		body, branch := switchBody(n.Cases, i)
		clause.Body = c.block(body)
		if branch == nil {
			s.join(c)
			continue
		}
		clause.Body.Append(branch)
		if !c.dead {
			incoming = &switchScope{depth: c.depth}
			incoming.join(c)
		}
	}
	c.switchScope = s.outer
	if s.live == nil {
		c.live, c.pinned, c.dead = live, pinned, true
	} else {
		c.live, c.pinned, c.dead = s.live, s.pinned, false
	}
}
