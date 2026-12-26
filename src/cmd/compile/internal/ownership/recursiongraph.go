// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
)

// Keep parallel edges distinct. Two calls to the same function may
// decrease different measures, or supply different entry bounds.
type recursiveCalls map[*ir.Func][]recursionSite // callee -> incoming calls

func (calls recursiveCalls) internal(group []*ir.Func) recursiveCalls {
	part := make(recursiveCalls, len(group))
	for _, fn := range group {
		part[fn] = nil
	}
	for _, fn := range group {
		for _, site := range calls[fn] {
			if _, ok := part[site.caller]; ok {
				part[fn] = append(part[fn], site)
			}
		}
	}
	return part
}

// cycles is the Tarjan walk from ir.VisitFuncsBottomUp on the remaining
// call sites. The original walk includes all references and closures.
// Here only an actual call can put a singleton in a cycle. Walking
// incoming edges instead of outgoing edges preserves the components.
func (calls recursiveCalls) cycles(group []*ir.Func) [][]*ir.Func {
	var parts [][]*ir.Func
	visitComponents(group, calls, func(site recursionSite) *ir.Func { return site.caller }, func(part []*ir.Func, cyclic bool) {
		if cyclic {
			parts = append(parts, slices.Clone(part))
		}
	})
	return parts
}
