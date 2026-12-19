// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"maps"

	"cmd/compile/internal/ir"
)

// Copies of the same pointer can coexist when both only read or
// when they access disjoint parts. Neither may move the allocation.
type sharedCopies map[*reborrow]sharedUse

type sharedUse struct {
	crosses  bool                // the loan crosses a potential move into another copy
	isolated bool                // every sibling crossed so far accesses disjoint parts
	reads    map[borrowSite]bool // additional proofs if the group can borrow
}

func (a *reborrow) sibling(b *reborrow) bool {
	return b != nil && a.direct && b.direct && a.place.root == b.place.root && !a.exclusive && !b.exclusive
}

func (s *sharedCopies) observe(a, b *reborrow, separate bool) {
	if *s == nil {
		*s = make(sharedCopies)
	}
	for _, c := range []*reborrow{a, b} {
		use, seen := (*s)[c]
		use.crosses = use.crosses || c == a
		use.isolated = separate && (!seen || use.isolated)
		(*s)[c] = use
	}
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
			// Disjoint parts need no additional read proofs. Use the
			// empty set so readCalls still checks that the graph
			// accounted for every store, including descendants.
			var points map[*flowPoint]bool
			if use.isolated {
				points = map[*flowPoint]bool{}
			}
			if reads, ok := c.writes.readCalls(nil, points); ok {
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
