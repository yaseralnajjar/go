// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "sync"

type counter struct {
	mu sync.Mutex
	n  int
}

var requests counter

func (c *counter) next() int {
	c.mu.Lock()
	c.n++
	n := c.n
	c.mu.Unlock()
	return n
}

type receipt struct {
	Request int
	Total   int
	Size    int
}
