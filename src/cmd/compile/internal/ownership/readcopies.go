// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// A read-only copy can stay live across another read-only copy of
// the same pointer, provided neither copy ever moves the allocation.
// Record the participants. The value is true for a loan
// that would cross a move if the second copy failed to borrow.
type sharedCopies map[*reborrow]bool

func (s *sharedCopies) observe(copies map[*ir.Name]*reborrow, x *ir.Name, p *flowPoint) bool {
	if p.def == nil || len(p.uses) != 1 {
		return false
	}
	a, b := copies[x], copies[p.def]
	if b == nil || a.exclusive || b.exclusive || a.writes != nil || b.writes != nil {
		return false
	}
	root := a.place.root
	if b.place.root != root || copies[root] != nil || !pointer(root.Type()) ||
		!directPointerCopy(x, root) || !directPointerCopy(p.def, root) {
		return false
	}
	if *s == nil {
		*s = make(sharedCopies)
	}
	(*s)[a] = true
	if _, ok := (*s)[b]; !ok {
		(*s)[b] = false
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
	for c := range s {
		if c.overlap {
			if conflict == nil {
				conflict = make(map[*ir.Name]bool)
			}
			conflict[c.place.root] = true
		}
	}
	for c, crosses := range s {
		if conflict[c.place.root] {
			c.overlap = c.overlap || crosses
		} else {
			c.needed = true
		}
	}
}
