// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Ry_atomics synchronizes goroutines with atomic integers while they have loans of
// slots that others overwrite. There is no data race.
package main

import (
	"runtime"
	"sync"
	"sync/atomic"

	"progs/live"
	lib "progs/ry_lib"
)

type node = lib.Node

type shared struct {
	lock  atomic.Int32
	turn  atomic.Int32
	seen  atomic.Int32
	flag  atomic.Bool
	slot  *node
	other *node
	ptr   atomic.Pointer[node]
}

func (s *shared) acquire() {
	for !s.lock.CompareAndSwap(0, 1) {
		runtime.Gosched()
	}
}

func (s *shared) release() { s.lock.Store(0) }

// locked reads under a lock, and looks at other atomics meanwhile.
//
//go:noinline
func (s *shared) locked() int {
	s.acquire()
	p := s.slot
	if s.flag.Load() {
		s.turn.Load()
	}
	q := p.Next
	for s.seen.Load() < 0 {
	}
	v := q.V - p.V
	s.release()
	return v
}

// after uses the loan after it has given the lock back.
//
//go:noinline
func (s *shared) after() int {
	s.acquire()
	p := s.slot
	q := p.Next
	s.release()
	for range 20 {
		s.flag.Load()
	}
	return q.V - p.V
}

// failed uses a loan over an operation that does not succeed.
//
//go:noinline
func (s *shared) failed() int {
	s.acquire()
	p := s.slot
	if s.lock.CompareAndSwap(5, 6) {
		return -1
	}
	v := p.Next.V - p.V
	s.release()
	return v
}

// peek is quiet, and lends.
//
//go:noinline
func (s *shared) peek() *node {
	if s.flag.Load() {
		return s.other
	}
	return s.slot
}

//go:noinline
func (s *shared) viaPeek() int {
	s.acquire()
	p := s.peek()
	s.release()
	runtime.Gosched()
	return p.Next.V - p.V
}

// handshake has a loan that the other side ends as soon as seen has changed.
//
//go:noinline
func (s *shared) handshake(n int32) int {
	for s.turn.Load() < n {
		runtime.Gosched()
	}
	p := s.other
	s.flag.Load()
	v := p.V
	s.seen.Store(n)
	for range 5 {
		s.turn.Load()
	}
	return v + p.Next.V - 2*p.V
}

// pointers loads what others replace at any time.
//
//go:noinline
func (s *shared) pointers() int {
	p := s.ptr.Load()
	q := p.Next
	if s.ptr.CompareAndSwap(q, nil) {
		return -1
	}
	return q.V - p.V
}

func round(i int) {
	if i%20 != 0 {
		return
	}
	var s shared
	s.slot, s.other = lib.Chain(i, 2), lib.Chain(i, 2)
	s.ptr.Store(lib.Chain(i, 2))
	var wg sync.WaitGroup
	for g := range 3 {
		wg.Go(func() {
			for j := range 200 {
				if g == 0 {
					s.acquire()
					s.slot = lib.Chain(j, 2)
					s.release()
					s.ptr.Store(lib.Chain(j, 2))
					if j%10 == 0 {
						live.Churn()
					}
					continue
				}
				live.Check(s.locked() == 1, "locked")
				live.Check(s.after() == 1, "after the lock")
				live.Check(s.failed() == 1, "failed")
				live.Check(s.viaPeek() == 1, "peek")
				live.Check(s.pointers() == 1, "pointers")
			}
		})
	}
	wg.Wait()
	wg.Go(func() {
		for n := int32(1); n <= 100; n++ {
			s.other = lib.Chain(int(n), 2)
			s.turn.Store(n)
			for s.seen.Load() < n {
				runtime.Gosched()
			}
		}
	})
	wg.Go(func() {
		for n := int32(1); n <= 100; n++ {
			live.Check(s.handshake(n) == 1, "handshake")
		}
	})
	wg.Wait()
}

func main() { live.Main("ry_atomics", round) }
