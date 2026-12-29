// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcphandlers && tcpsnapshots

package stats

import "sync/atomic"

// Counters tracks active connections and bytes served. The zero value is ready for use.
type Counters struct {
	current atomic.Value
}

type totals struct {
	active, total int
}

// Publish the active connection count and byte total as one record.
// A failed replacement must retry from the latest version, including
// the race to install the first record.
func (c *Counters) change(active, n int) {
	for {
		before, ok := c.current.Load().(totals)
		next := totals{before.active + active, before.total + n}
		if !ok {
			if c.current.CompareAndSwap(nil, next) {
				return
			}
		} else if c.current.CompareAndSwap(before, next) {
			return
		}
	}
}

// Start records an accepted connection.
func (c *Counters) Start() { c.change(1, 0) }

// Finish records the bytes served before a connection closed.
func (c *Counters) Finish(n int) { c.change(-1, n) }

// Snapshot returns the active connection count and byte total together.
func (c *Counters) Snapshot() (int, int) {
	current, ok := c.current.Load().(totals)
	if !ok {
		return 0, 0
	}
	return current.active, current.total
}
