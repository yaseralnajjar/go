// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcphandlers && tcpsnapshots

package main

import "sync/atomic"

type counters struct {
	current atomic.Value
}

type totals struct {
	active, total int
}

// Publish the active connection count and byte total as one record.
// A failed replacement must retry from the latest version, including
// the race to install the first record.
func (s *service) change(active, n int) {
	for {
		before, ok := s.counts.current.Load().(totals)
		next := totals{before.active + active, before.total + n}
		if !ok {
			if s.counts.current.CompareAndSwap(nil, next) {
				return
			}
		} else if s.counts.current.CompareAndSwap(before, next) {
			return
		}
	}
}

func (s *service) start()       { s.change(1, 0) }
func (s *service) finish(n int) { s.change(-1, n) }
func (s *service) snapshot() (int, int) {
	current, ok := s.counts.current.Load().(totals)
	if !ok {
		return 0, 0
	}
	return current.active, current.total
}
