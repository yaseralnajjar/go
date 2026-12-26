// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Enumerate every nesting of loops and switches through depth six.
// The lexical checker, liveness graph and release verifier must agree
// on the destination and the number of outer owners to preserve.
func TestBranchTargets(t *testing.T) {
	initReleaseTestTypes()
	const maxDepth = 6
	var labels [maxDepth + 1]types.Sym // includes one out-of-scope name
	for depth := 1; depth <= maxDepth; depth++ {
		for loops := 0; loops < 1<<depth; loops++ {
			var c checker
			var audit fixedAudit
			var targets flowTargets
			var exits, posts [maxDepth]flowPoint
			lastLoop := -1
			for i := range depth {
				label := &labels[i]
				loop := loops&(1<<i) != 0
				audit.targets = append(audit.targets, frameTarget{label: label, entry: i, loop: loop})
				var post *flowPoint
				if loop {
					lastLoop = i
					post = &posts[i]
					c.loops = append(c.loops, loopScope{label: label, firstOwner: i})
				} else {
					c.switchScope = &switchScope{label: label, outer: c.switchScope, loops: len(c.loops), firstOwner: i}
				}
				targets = targets.enter(label, &exits[i], post)
			}
			for _, op := range []ir.Op{ir.OBREAK, ir.OCONTINUE, ir.OGOTO} {
				for j := -1; j <= depth; j++ {
					var label *types.Sym
					want := j
					if j < 0 {
						want = depth - 1
						if op == ir.OCONTINUE {
							want = lastLoop
						}
					} else {
						label = &labels[j]
					}
					valid := want >= 0 && want < depth && op != ir.OGOTO && (op == ir.OBREAK || loops&(1<<want) != 0)
					b := ir.NewBranchStmt(src.NoXPos, op, label)
					first, ok := c.branch(b)
					target := audit.branch(b)
					if ok != valid || (target != nil) != valid || valid && (first != want || target.entry != want) {
						t.Fatalf("depth %d loops %b %v label %d: got (%d, %t), %+v; want (%d, %t)", depth, loops, op, j, first, ok, target, want, valid)
					}
					if j < 0 && !valid {
						continue
					} // no enclosing destination
					g := newForwardGraph()
					p := g.stmt(b, nil, targets)
					succ := g.forward.next[p]
					if g.valid != valid || !valid && len(succ) != 0 {
						t.Fatalf("depth %d loops %b %v label %d: graph validity %t, edges %d", depth, loops, op, j, g.valid, len(succ))
					}
					if valid {
						dest := &exits[want]
						if op == ir.OCONTINUE {
							dest = &posts[want]
						}
						if len(succ) != 1 || succ[0] != dest {
							t.Fatalf("depth %d loops %b %v label %d: wrong successor", depth, loops, op, j)
						}
					}
				}
			}
		}
	}
}
