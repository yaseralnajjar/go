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
	var stack []*ir.Func
	id := make(map[*ir.Func]int, len(group))
	var visit func(*ir.Func) int
	visit = func(fn *ir.Func) int {
		if n := id[fn]; n != 0 {
			return n
		}
		n := len(id) + 1
		id[fn] = n
		base := len(stack)
		stack = append(stack, fn)
		low := n + 1
		for _, site := range calls[fn] {
			low = min(low, visit(site.caller))
		}
		if low >= n {
			if low == n {
				parts = append(parts, slices.Clone(stack[base:]))
			}
			for _, x := range stack[base:] {
				id[x] = len(group) + 1
			}
			stack = stack[:base]
		}
		return low
	}
	for _, fn := range group {
		visit(fn)
	}
	return parts
}
