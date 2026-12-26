// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
)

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

// The same pointer may occur in multiple argument positions. All of
// them are evaluated at one point and require separate effect proofs.
type borrowCall struct {
	call *ir.CallExpr
	arg  *ir.Name
}

type borrowStore struct {
	borrowCall // zero for a definite store
	point      *flowPoint
	next       *borrowStore
}

// Each store or possible writer occurs once. A loan covers a contiguous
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

func (g *flowGraph) recordCall(call *ir.CallExpr, arg *ir.Name, c *reborrow) {
	if g.calls == nil {
		g.calls = make(map[borrowCall]*borrowStore)
	}
	key := borrowCall{call, arg}
	if g.calls[key] == nil {
		store := &borrowStore{borrowCall: key}
		g.calls[key] = store
		c.addStores(store, store)
	}
}

func (g *flowGraph) bindCall(call *ir.CallExpr, arg *ir.Name, p *flowPoint) {
	if store := g.calls[borrowCall{call, arg}]; store != nil {
		if store.point != nil && store.point != p {
			g.valid = false
		}
		store.point = p
	}
}

// Reuse the traversal storage across loans in the same function.
type borrowPaths struct {
	branches map[*flowPoint][]*flowPoint
	seen     map[*flowPoint]bool
	work     []*flowPoint
}

// Every access that can precede or follow a shared read within this
// loan must be compatible with that read. A direct store conflicts.
// A call can still qualify if the callee never writes the argument.
func (s *borrowPaths) conflict(name *ir.Name, c *reborrow) bool {
	w := c.writes
	if len(w.readers) == 0 {
		return false
	}
	if s.seen == nil {
		s.seen = make(map[*flowPoint]bool)
	}
	clear(s.seen)
	s.mark(name, w.readers, false)
	s.mark(name, w.readers, true)
	var ok bool
	c.reads, ok = w.readCalls(c.reads, s.seen)
	return !ok
}

// Collect the read proofs needed at the selected points. A nil set
// selects every use, including calls through copies and projections.
// Stay within this loan's segment even if a parent added more stores.
func (w *borrowWrites) readCalls(reads map[borrowSite]bool, points map[*flowPoint]bool) (map[borrowSite]bool, bool) {
	for store := w.first; ; store = store.next {
		if store == nil || store.point == nil {
			return nil, false // the graph must account for every store
		}
		if _, shared := points[store.point]; points == nil || shared {
			if store.call == nil || store.arg == nil || !slices.Contains(store.call.Args, ir.Node(store.arg)) {
				return nil, false
			}
			reads = addBorrowSites(reads, store.call, store.arg)
		}
		if store == w.last {
			return reads, true
		}
	}
}

// Keep the two walks separate. Turning around at a common predecessor
// would connect disjoint branches. A fresh binding ends both walks,
// even when a loop reaches the same declaration again.
func (s *borrowPaths) mark(name *ir.Name, readers map[*flowPoint]bool, forward bool) {
	for p := range readers {
		s.work = append(s.work, p)
	}
	for len(s.work) > 0 {
		p := s.work[len(s.work)-1]
		s.work = s.work[:len(s.work)-1]
		if p.def == name {
			continue
		}
		if dir, ok := s.seen[p]; ok && dir == forward {
			continue
		}
		s.seen[p] = forward
		if !forward {
			s.work = append(s.work, p.pred...)
		} else if p.succ != nil {
			s.work = append(s.work, p.succ)
			s.work = append(s.work, s.branches[p]...)
		}
	}
}
