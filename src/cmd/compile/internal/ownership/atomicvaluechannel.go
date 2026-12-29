// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
)

// Give each distinct make in a cell's closed set of channels an ordinal.
// Store, Swap and both sides of CompareAndSwap use the same numbering.
// The caller has already checked the dynamic type, including direction.
// Neither a channel address nor a pointer into a worker frame is published.
func (c *valueCell) identity(value ir.Node, x *ir.Name) ir.Node {
	i := slices.Index(c.channels, x)
	if i < 0 {
		i = len(c.channels)
		c.channels = append(c.channels, x)
	}
	return ir.NewInt(value.Pos(), int64(i+1))
}

// Each identity must denote a single creation in the entry frame. Every
// projected operation goes through the usual channel analysis, which
// checks transfers, closure, cancellation and retirement of that handle.
func (p *valuePlan) checkChannelRoots(main *ir.Func) bool {
	for _, cell := range p.order {
		for _, x := range p.cells[cell].channels {
			if main == nil || !stableChannel(main, x) || !slices.Contains(main.Body, x.Defn) {
				reject(x, "atomic.Value channel needs a single stable creation in main")
				return false
			}
			if p.handles == nil {
				p.handles = make(channelChoices)
			}
		}
	}
	return true
}
