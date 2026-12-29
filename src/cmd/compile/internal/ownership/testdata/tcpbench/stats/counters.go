// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcphandlers && !tcpsnapshots

package stats

import "sync"

// Counters tracks active connections and bytes served. The zero value is ready for use.
type Counters struct {
	mu            sync.Mutex
	active, total int
}

// Start records an accepted connection.
func (c *Counters) Start() {
	c.mu.Lock()
	c.active++
	c.mu.Unlock()
}

// Finish records the bytes served before a connection closed.
func (c *Counters) Finish(n int) {
	c.mu.Lock()
	c.total += n
	c.active--
	c.mu.Unlock()
}

// Snapshot returns the active connection count and byte total together.
func (c *Counters) Snapshot() (int, int) {
	c.mu.Lock()
	active, total := c.active, c.total
	c.mu.Unlock()
	return active, total
}
