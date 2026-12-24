// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcphandlers && !tcpsnapshots

package main

import "sync"

type counters struct {
	mu            sync.Mutex
	active, total int
}

func (s *service) start() {
	s.counts.mu.Lock()
	s.counts.active++
	s.counts.mu.Unlock()
}

func (s *service) finish(n int) {
	s.counts.mu.Lock()
	s.counts.total += n
	s.counts.active--
	s.counts.mu.Unlock()
}

func (s *service) snapshot() (int, int) {
	s.counts.mu.Lock()
	active, total := s.counts.active, s.counts.total
	s.counts.mu.Unlock()
	return active, total
}
