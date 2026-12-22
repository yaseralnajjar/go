// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package store publishes a sequence number and two correlated readings.
package store

import "sync"

type Version[T any] struct {
	Seq  int
	Pair [2]T
}

var current = &Version[int]{Pair: [2]int{0, 1}}
var mu sync.RWMutex

// Advance returns the previous version. Another writer may already
// have replaced the current version by the time we read the old one.
func Advance() Version[int] {
	mu.Lock()
	old := current
	n := old.Seq + 1
	current = &Version[int]{n, [2]int{n, n + 1}}
	mu.Unlock()
	return *old
}

func Read() Version[int] {
	mu.RLock()
	saved := current
	mu.RUnlock()
	return *saved
}
