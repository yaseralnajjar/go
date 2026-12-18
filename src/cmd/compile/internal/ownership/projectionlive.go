// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"math/bits"
	"slices"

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
	for _, p := range g.uses[x] {
		if parts.seed(p, x, s.through) == 0 {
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

// Each bit denotes one distinct interval relative to the same pointer.
// A zero mask means we cannot represent the entire access.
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
func (parts *projectionSet) seed(p *flowPoint, x *ir.Name, through map[*ir.Name]projectionSet) uint64 {
	var mask uint64
	if p.def != nil && len(p.uses) == 1 && p.uses[0].root == x {
		if child := through[p.def]; child != nil {
			for _, l := range child {
				l.root = x
				bit := parts.add(l)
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
			bit := parts.add(u.loan)
			if bit == 0 {
				return 0
			}
			mask |= bit
		}
	}
	return mask
}

// Seed the actual use points too, since operands of one statement
// may coexist. An unknown projection or a call uses the entire place.
// If a set would exceed one word, retain the original whole-loan check.
func (s *liveProjections) compute(x *ir.Name, uses []*flowPoint) {
	clear(s.live)
	s.parts = s.parts[:0]
	s.work = s.work[:0]
	if s.live == nil {
		s.live = make(map[*flowPoint]uint64)
	}
	for _, p := range uses {
		mask := s.parts.seed(p, x, s.through)
		if mask == 0 {
			clear(s.live)
			return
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
}
