// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// Resolve a drain per launch, not per synchronization object. A later
// generation must neither inherit a previous drain nor hide it from a
// borrower of an earlier generation. Both record projections and local
// bindings use this order before lifting. The channel pass rechecks the
// exact wait for every launch whose borrow ended at a replacement.
type borrowOrder struct {
	tasks   *taskChecks
	starts  map[int][]workerStart
	pending map[*ir.Name][]*ir.GoDeferStmt
	ended   map[*ir.GoDeferStmt]ir.Node
}

func (tasks *taskChecks) borrowOrder(main *ir.Func) *borrowOrder {
	o := &borrowOrder{
		tasks:   tasks,
		starts:  make(map[int][]workerStart),
		pending: make(map[*ir.Name][]*ir.GoDeferStmt),
		ended:   make(map[*ir.GoDeferStmt]ir.Node),
	}
	for i, w := range tasks.workerStarts(main.Body) {
		o.starts[i] = append(o.starts[i], w)
	}
	return o
}

func (o *borrowOrder) advance(i int, stmt ir.Node) []workerStart {
	starts := o.starts[i]
	for _, w := range starts {
		ch := o.tasks.launches[w.site]
		if ch == nil {
			continue
		}
		if w.outer != nil {
			// Every iteration includes its own verified drain.
			o.ended[w.site] = w.outer
		} else {
			o.pending[ch] = append(o.pending[ch], w.site)
		}
	}
	if ch := o.tasks.waits[stmt]; ch != nil {
		for _, site := range o.pending[ch] {
			o.ended[site] = stmt
		}
		delete(o.pending, ch)
	}
	return starts
}

func (o *borrowOrder) release(readers map[*ir.GoDeferStmt]bool) bool {
	for site := range readers {
		wait := o.ended[site]
		if wait == nil {
			return false
		}
		if old := o.tasks.borrowWaits[site]; old != nil && old != wait {
			return false
		}
	}
	for site := range readers {
		if o.tasks.borrowWaits == nil {
			o.tasks.borrowWaits = make(map[*ir.GoDeferStmt]ir.Node)
		}
		o.tasks.borrowWaits[site] = o.ended[site]
	}
	return true
}

// Verify the exact drain again after lifting. A delegated wait does
// not restore access in main, even if the channel is the same.
func (tasks *taskChecks) verifyBorrowWaits(main *ir.Func, joins channelJoins) bool {
	for site, wait := range tasks.borrowWaits {
		end, ok := joins[site]
		if !ok || end.waiter != nil || end.at < 0 || end.at >= len(main.Body) || main.Body[end.at] != wait {
			return false
		}
	}
	return true
}
