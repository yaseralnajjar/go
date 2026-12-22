// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package leaf stores a pair of readings and their sequence number.
package leaf

import "sync"

type Reading struct {
	First, Last int
}

type Sample struct {
	Values [2]Reading
	Seq    int
}

var (
	mu      sync.RWMutex
	current Sample
)

func Publish(next Sample) {
	mu.Lock()
	current = next
	current.Values[1] = current.Values[0]
	mu.Unlock()
}

func Load() (Sample, Reading, int) {
	mu.RLock()
	defer mu.RUnlock()
	return current, current.Values[1], current.Seq
}
