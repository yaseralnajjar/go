// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmp"
	"math/bits"
	"slices"
	"sort"

	"cmd/compile/internal/ir"
)

// A pointer copy keeps the allocation live, but may need only some
// fields or array elements at a given point. Index the distinct byte
// intervals used through one copy, then propagate sets of intervals
// backwards. A join needs the union, including uses on a backedge.
//
// This refines conflicts only. The ordinary liveOut walk still decides
// whether the source must remain an owner, even for disjoint accesses.
type liveProjections struct {
	name  *ir.Name
	parts projectionSet
	live  map[*flowPoint]uint64
	work  []*flowPoint
	wide  *projectionQuery // non-nil when the binding needs more than one word

	chain   []pointerCopy
	copies  map[*ir.Name]*reborrow
	through map[*ir.Name]projectionSet // parts needed at each direct copy
}

// disjoint reports whether no current or future use through x can
// touch an access that intersects base. Translate each projection
// separately. The hull of two fields includes every field between them.
func (s *liveProjections) disjoint(g *flowGraph, x *ir.Name, at *flowPoint, base, access loan) bool {
	// A replacement or whole-value access can affect every part.
	// Only a fixed base gives the projection a known byte offset.
	if access.lo <= base.lo && base.hi <= access.hi || access.hi < 0 ||
		base.hi < 0 || base.ranged || base.viaRelay || !pointer(base.root.Type()) {
		return false
	}
	if s.name != x {
		if len(s.chain) != 0 && s.through == nil {
			s.indexCopies(g)
		}
		s.name = x
		s.compute(x, g.uses[x])
	}
	if q := s.wide; q != nil {
		// Projecting a union onto "may conflict with this access"
		// distributes over every join. Keep one word per point even
		// for large records, and reuse the answer at other points.
		switch {
		case q.base != base:
			q.base, q.access = base, access
			q.ranges = q.ranges[:0]
			s.propagate(x, g.uses[x], q.index)
			q.finish()
		case q.access == access:
		case q.excludes(access):
			return s.live[at] != 0
		default:
			q.access = access
			s.propagate(x, g.uses[x], q.classify)
		}
		return s.live[at] == projectionSeparate
	}
	mask := s.live[at]
	if mask == 0 {
		return false
	}
	for ; mask != 0; mask &= mask - 1 {
		part := s.parts[bits.TrailingZeros64(mask)]
		if access.overlaps(part.relativeTo(base)) {
			return false
		}
	}
	return true
}

// A direct copy r := q reads only the pointer itself.
// Before the copy, q must reserve every part that r can use. Collect
// those parts from the leaves up. After the copy, the ordinary walk
// for r checks each ancestor with the precision of its own live range.
//
// A move, escape or opaque binding must still reserve the whole place.
// Only look through intact, eligible edges of the reborrow graph. Leave
// the original uses alone so that liveOut still sees each pointer copy.
func (s *liveProjections) indexCopies(g *flowGraph) {
	s.through = make(map[*ir.Name]projectionSet)
	for _, edge := range slices.Backward(s.chain) {
		child := s.copies[edge.dest]
		if child == nil || !child.direct || scalar(edge.dest.Type().Elem()) ||
			child.parent == nil || child.parent != s.copies[edge.source] {
			continue
		}
		s.summarize(g, edge.dest)
	}
}

func (s *liveProjections) summarize(g *flowGraph, x *ir.Name) projectionSet {
	var parts projectionSet
	// Copy summaries outlive the current query and must contain
	// every interval. Index wide summaries to avoid quadratic scans.
	var seen map[loan]bool
	add := func(l loan) uint64 {
		if len(parts) < 64 {
			return parts.add(l)
		}
		if seen == nil {
			seen = make(map[loan]bool, len(parts))
			for _, part := range parts {
				seen[part] = true
			}
		}
		if !seen[l] {
			seen[l] = true
			parts = append(parts, l)
		}
		return 1
	}
	for _, p := range g.uses[x] {
		if s.seed(p, x, add) == 0 {
			parts = nil
			break
		}
	}
	s.through[x] = parts
	return parts
}

// Compare the parts that are still live through x with every part
// that the new sibling may use. Direct siblings have the same origin.
// An earlier child of x can also reach this point. Its own liveness
// walk must prove separation too, in the coordinates of the ancestor.
func (s *liveProjections) separate(g *flowGraph, x *ir.Name, p *flowPoint, base loan) bool {
	if scalar(p.def.Type().Elem()) {
		return false
	}
	if s.through == nil {
		s.indexCopies(g)
	}
	parts, ok := s.through[p.def]
	if !ok {
		// A copy of the original owner has no incoming reborrow edge.
		parts = s.summarize(g, p.def)
	}
	for _, l := range parts {
		if l.overlaps(base) && !s.disjoint(g, x, p, base, l) {
			return false
		}
	}
	return len(parts) != 0
}

// A query uses two bits, distinguishing an unreachable use from a
// known disjoint use. A conflicting use wins over every disjoint use.
type projectionQuery struct {
	base, access loan
	ranges       []projectionSpan
}

// Index the bounding intervals during the first solve for a base.
// A gap proves separation at every point. Inside the union we still
// need the precise pattern and the flow graph, including backedges.
type projectionSpan struct{ lo, hi int64 }

func (q *projectionQuery) index(l loan) uint64 {
	part := l.relativeTo(q.base)
	q.ranges = append(q.ranges, projectionSpan{part.lo, part.hi})
	return q.compare(part)
}

func (q *projectionQuery) finish() {
	slices.SortFunc(q.ranges, func(a, b projectionSpan) int { return cmp.Compare(a.lo, b.lo) })
	n := 0
	for _, r := range q.ranges {
		if r.hi < 0 {
			q.ranges = nil
			return
		}
		if n > 0 && r.lo <= q.ranges[n-1].hi {
			q.ranges[n-1].hi = max(r.hi, q.ranges[n-1].hi)
		} else {
			q.ranges[n] = r
			n++
		}
	}
	q.ranges = q.ranges[:n]
}

func (q *projectionQuery) excludes(access loan) bool {
	if len(q.ranges) == 0 {
		return false
	}
	i := sort.Search(len(q.ranges), func(i int) bool { return q.ranges[i].hi > access.lo })
	return i == len(q.ranges) || q.ranges[i].lo >= access.hi
}

const (
	projectionSeparate uint64 = 1 << iota
	projectionConflict
)

func (q *projectionQuery) classify(l loan) uint64 {
	return q.compare(l.relativeTo(q.base))
}

func (q *projectionQuery) compare(part loan) uint64 {
	if q.access.overlaps(part) {
		return projectionConflict
	}
	return projectionSeparate
}

// The common case encodes every distinct interval in one word.
type projectionSet []loan

func (parts *projectionSet) add(l loan) uint64 {
	i := slices.Index(*parts, l)
	if i < 0 {
		i = len(*parts)
		if i == 64 {
			return 0
		}
		*parts = append(*parts, l)
	}
	return 1 << i
}

// Replace only the sole use in a direct copy. All other operations
// retain their original ranges, including a whole use for an unknown
// subscript. A partial result must never be used after overflow.
func (s *liveProjections) seed(p *flowPoint, x *ir.Name, encode func(loan) uint64) uint64 {
	var mask uint64
	if p.def != nil && len(p.uses) == 1 && p.uses[0].root == x {
		if child := s.through[p.def]; child != nil {
			for _, l := range child {
				l.root = x
				bit := encode(l)
				if bit == 0 {
					return 0
				}
				mask |= bit
			}
			return mask
		}
	}
	for _, u := range p.uses {
		if u.root == x {
			bit := encode(u.loan)
			if bit == 0 {
				return 0
			}
			mask |= bit
		}
	}
	return mask
}

// Most bindings can answer every conflict query from one fixed
// point. For wider bindings defer the solve until the access is known.
func (s *liveProjections) compute(x *ir.Name, uses []*flowPoint) {
	s.parts = s.parts[:0]
	s.wide = nil
	if !s.propagate(x, uses, s.parts.add) {
		s.wide = new(projectionQuery)
	}
}

// Seed the actual use points too, since operands of one statement
// may coexist. An unknown projection or a call uses the entire place.
// Never expose a partial set if the encoding overflows.
func (s *liveProjections) propagate(x *ir.Name, uses []*flowPoint, encode func(loan) uint64) bool {
	clear(s.live)
	s.work = s.work[:0]
	if s.live == nil {
		s.live = make(map[*flowPoint]uint64)
	}
	for _, p := range uses {
		mask := s.seed(p, x, encode)
		if mask == 0 {
			clear(s.live)
			return false
		}
		s.live[p] = mask
		s.work = append(s.work, p)
	}
	for len(s.work) != 0 {
		i := len(s.work) - 1
		p := s.work[i]
		s.work = s.work[:i]
		mask := s.live[p]
		for _, prev := range p.pred {
			if prev.def == x || mask&^s.live[prev] == 0 {
				continue
			}
			s.live[prev] |= mask
			s.work = append(s.work, prev)
		}
	}
	return true
}
