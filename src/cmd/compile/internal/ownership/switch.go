// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"maps"

	"cmd/compile/internal/ir"
)

// A switch can be left by a break, by completing a case, or by matching
// no case. Only paths reaching the join contribute to the continuation.
type switchScope struct {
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

func (c *checker) switchStmt(n *ir.SwitchStmt) {
	if n.Label != nil || len(n.Compiled) != 0 || n.Tag != nil && n.Tag.Op() == ir.OTYPESW {
		reject(n, "expected an unlabeled scalar switch")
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

	s := &switchScope{outer: c.switchScope, loops: len(c.loops), depth: c.depth, firstOwner: len(c.heap)}
	c.switchScope = s
	if !hasDefault {
		s.join(c)
	}
	live, pinned, dead := c.live, c.pinned, c.dead
	for _, clause := range n.Cases {
		c.live, c.pinned, c.dead = maps.Clone(live), maps.Clone(pinned), dead
		clause.Body = c.block(clause.Body)
		s.join(c)
	}
	c.switchScope = s.outer
	if s.live == nil {
		c.live, c.pinned, c.dead = live, pinned, true
	} else {
		c.live, c.pinned, c.dead = s.live, s.pinned, false
	}
}
