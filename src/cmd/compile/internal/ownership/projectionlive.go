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
	parts []loan
	live  map[*flowPoint]uint64
	work  []*flowPoint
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
		var mask uint64
		for _, u := range p.uses {
			if u.root != x {
				continue
			}
			i := slices.Index(s.parts, u.loan)
			if i < 0 {
				i = len(s.parts)
				if i == 64 {
					clear(s.live)
					return
				}
				s.parts = append(s.parts, u.loan)
			}
			mask |= 1 << i
		}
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
