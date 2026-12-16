// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// A scalar store has a definite point of effect. Other writers still
// require exclusivity for the whole loan.
func scalarStore(place, stmt ir.Node) bool {
	if place == nil || !scalarProjection(place) {
		return false
	}
	switch s := stmt.(type) {
	case *ir.AssignStmt:
		return s.X == place && !s.Def && s.Y != place
	case *ir.AssignOpStmt:
		return s.X == place && s.Y != place
	}
	return false
}

type borrowStore struct {
	point *flowPoint
	next  *borrowStore
}

// Each statement occurs once in the list. A loan covers a contiguous
// run of stores, including those made through its descendants.
type borrowWrites struct {
	first, last *borrowStore
	readers     map[*flowPoint]bool
}

// Join disjoint runs, descendants first. Each child has exactly one
// parent. Its end stays fixed when the parent appends a sibling.
func (c *reborrow) addStores(first, last *borrowStore) {
	if c.writes == nil {
		c.writes = &borrowWrites{first: first, last: last}
		return
	}
	c.writes.last.next = first
	c.writes.last = last
}

func (g *flowGraph) recordStore(stmt ir.Node, c *reborrow) {
	if g.stores == nil {
		g.stores = make(map[ir.Node]*borrowStore)
	}
	if g.stores[stmt] != nil {
		g.valid = false
		return
	}
	store := new(borrowStore)
	g.stores[stmt] = store
	c.addStores(store, store)
}

// Reuse the traversal storage across loans in the same function.
type borrowPaths struct {
	seen         map[*flowPoint]bool
	points, work []*flowPoint
}

func (s *borrowPaths) conflict(name *ir.Name, w *borrowWrites) bool {
	if len(w.readers) == 0 {
		return false
	}
	s.points = s.points[:0]
	for store := w.first; ; store = store.next {
		if store == nil || store.point == nil {
			return true // the graph must account for every store
		}
		s.points = append(s.points, store.point)
		if store == w.last {
			break
		}
	}
	n := len(s.points)
	for p := range w.readers {
		s.points = append(s.points, p)
	}
	writes, reads := s.points[:n], s.points[n:]
	return s.reaches(name, reads, writes) || s.reaches(name, writes, reads)
}

// A common predecessor alone is harmless. Reject only if an access
// can reach the other kind within a single loan. Stop at a fresh
// definition, including on a loop backedge.
func (s *borrowPaths) reaches(name *ir.Name, from, to []*flowPoint) bool {
	if s.seen == nil {
		s.seen = make(map[*flowPoint]bool)
	}
	clear(s.seen)
	for _, p := range from {
		s.seen[p] = true
	}
	s.work = append(s.work[:0], to...)
	for len(s.work) > 0 {
		p := s.work[len(s.work)-1]
		s.work = s.work[:len(s.work)-1]
		if p.def == name {
			continue
		}
		if start, ok := s.seen[p]; ok {
			if start {
				return true
			}
			continue
		}
		s.seen[p] = false
		s.work = append(s.work, p.pred...)
	}
	return false
}
