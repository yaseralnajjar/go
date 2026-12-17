// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"maps"

	"cmd/compile/internal/ir"
)

// A read-only copy can stay live across another read-only copy of
// the same pointer, provided neither copy ever moves the allocation.
type sharedCopies map[*reborrow]sharedUse

type sharedUse struct {
	crosses bool                // the loan crosses a potential move into another copy
	reads   map[sharedRead]bool // additional proofs if the group can borrow
}

func (s *sharedCopies) observe(a, b *reborrow) bool {
	if b == nil || !a.direct || !b.direct || a.place.root != b.place.root || a.exclusive || b.exclusive {
		return false
	}
	if *s == nil {
		*s = make(sharedCopies)
	}
	(*s)[a] = sharedUse{crosses: true}
	if _, ok := (*s)[b]; !ok {
		(*s)[b] = sharedUse{}
	}
	return true
}

func directPointerCopy(x, root *ir.Name) bool {
	as, ok := x.Defn.(*ir.AssignStmt)
	if !ok || !as.Def || as.X != x || as.Y != root || len(as.Init()) != 1 {
		return false
	}
	d, ok := as.Init()[0].(*ir.Decl)
	return ok && d.X == x
}

// Resolve the group only after checking all other uses of the source.
// In particular the last copy must borrow even if p itself is dead.
// If any member conflicts, restore the normal move checks for all.
func (s sharedCopies) resolve() {
	var conflict map[*ir.Name]bool
	for c, use := range s {
		// A sibling can observe a write even if the original
		// owner is never read again. Check every potential writer.
		if !c.overlap {
			if c.writes == nil {
				continue
			}
			if reads, ok := c.writes.readCalls(nil, nil); ok {
				use.reads = reads
				s[c] = use
				continue
			}
		}
		if conflict == nil {
			conflict = make(map[*ir.Name]bool)
		}
		conflict[c.place.root] = true
	}
	for c, use := range s {
		if conflict[c.place.root] {
			c.overlap = c.overlap || use.crosses
			continue
		}
		c.needed = true
		// Commit the additional checks only for a group that borrows.
		// Preserve any obligations from overlapping reads of the owner.
		if reads := use.reads; reads != nil {
			maps.Copy(reads, c.reads)
			c.reads = reads
		}
	}
}
