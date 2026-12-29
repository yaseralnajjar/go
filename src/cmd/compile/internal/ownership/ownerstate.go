// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"maps"

	"cmd/compile/internal/ir"
)

// ownerState is the set of facts on a control-flow edge. Reads require
// definite initialization. A single pending defer can prevent a move.
// Cleanup slots belong to the enclosing lexical scope even on paths
// where an owner has moved or has yet to be initialized.
type ownerState struct {
	live     map[*ir.Name]int  // declaration depth, or -1 for an incoming borrow
	pinned   map[*ir.Name]bool // defer saved the current value
	observed map[*ir.Name]bool // defer will read the slot at exit
	dead     bool              // no path reaches the next statement
}

func (s ownerState) clone() ownerState {
	s.live = maps.Clone(s.live)
	s.pinned = maps.Clone(s.pinned)
	s.observed = maps.Clone(s.observed)
	return s
}

// join accumulates reachable predecessors at depth. The zero value has
// no incoming edges. A labeled branch may leave several scopes before
// reaching its target, so exclude their locals even on the first edge.
func (s *ownerState) join(edge ownerState, depth int) {
	if edge.dead || edge.live == nil {
		return
	}
	if s.live == nil || s.dead {
		*s = edge.clone()
		for p, d := range s.live {
			if d > depth {
				delete(s.live, p)
			}
		}
		return
	}
	for p, d := range s.live {
		if edge.live[p] != d {
			delete(s.live, p)
		}
	}
	mergeLoans(&s.pinned, edge.pinned)
	mergeLoans(&s.observed, edge.observed)
}

func mergeLoans(dst *map[*ir.Name]bool, src map[*ir.Name]bool) {
	if len(src) == 0 {
		return
	}
	if *dst == nil {
		*dst = maps.Clone(src)
	} else {
		maps.Copy(*dst, src)
	}
}
