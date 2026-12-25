// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Readers save a channel at launch. Rotate the notification channel
// both before and after closing it and verify the exact set woken.
package main

import (
	"sync"
	"time"
)

type service struct {
	mu       sync.Mutex
	finished int
	changed  chan struct{}
	results  chan int
}

func (s *service) wait(ch chan struct{}, id int) {
	v := id
	select {
	case <-ch:
	case <-time.After(8 * time.Second):
		v = 0
	}
	s.mu.Lock()
	s.finished++
	s.mu.Unlock()
	s.results <- v
}

func (s *service) publish() {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *service) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.finished
}

func main() {
	s := &service{changed: make(chan struct{}), results: make(chan int, 8)}
	first := s.changed
	for range 64 {
		go s.wait(first, 1)
	}
	s.publish()
	if first == s.changed {
		return
	}
	for range 64 {
		go s.wait(s.changed, 2)
	}
	for range 64 {
		if <-s.results != 1 {
			return
		}
	}
	second := s.changed
	s.changed = make(chan struct{})
	for range 64 {
		go s.wait(s.changed, 3)
	}
	close(second)
	for range 64 {
		if <-s.results != 2 {
			return
		}
	}
	close(s.changed)
	for range 64 {
		if <-s.results != 3 {
			return
		}
	}
	if s.count() == 192 {
		println("ok")
	}
}
