// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcphandlers

package main

import (
	"sync"
	"syscall"
	"time"
)

const connectionsPerWorker = 1

// On shutdown, the acceptor reports how many handlers the drain must
// account for. Handler results can arrive on either side of that report.
type report struct {
	final bool
	count int
}

// Handlers update the service counters independently of the order
// in which the main goroutine receives completion notifications.
type service struct {
	mu            sync.Mutex
	active, total int
}

func (s *service) start() {
	s.mu.Lock()
	s.active++
	s.mu.Unlock()
}

func (s *service) finish(n int) {
	s.mu.Lock()
	s.total += n
	s.active--
	s.mu.Unlock()
}

func (s *service) snapshot() (int, int) {
	s.mu.Lock()
	active, total := s.active, s.total
	s.mu.Unlock()
	return active, total
}

func (s *service) handle(fd, port int, results chan<- *report) {
	s.start()
	n := echo(fd, port)
	if err := syscall.Close(fd); err != nil {
		n = -6
	}
	s.finish(n)
	r := new(report)
	r.count = n
	results <- r
}

func (s *service) acceptAll(listener int, results chan<- *report) {
	handle := s.handle
	accepted := 0
	for {
		fd, port := accept(listener)
		if fd < 0 {
			break
		}
		go handle(fd, port, results)
		accepted++
	}
	r := new(report)
	r.final = true
	r.count = accepted
	results <- r
}

// EOF stops acceptance without disturbing connections already in flight.
func shutdown(listener int, stopped chan<- bool) {
	var b [1]byte
	for {
		n, err := syscall.Read(0, b[:])
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			stopped <- false
			return
		}
		if n == 0 {
			break
		}
	}
	err := syscall.Shutdown(listener, syscall.SHUT_RDWR)
	stopped <- err == nil
}

func main() {
	listener := listen()
	if listener < 0 {
		return
	}
	defer syscall.Close(listener)
	results := make(chan *report, 8)
	stopped := make(chan bool)
	s := &service{}
	go s.acceptAll(listener, results)
	go shutdown(listener, stopped)

	accepted, completed := -1, 0
	closing := false
	for !closing || completed != accepted {
		select {
		case ok := <-stopped:
			if !ok {
				return
			}
			closing = true
		case r := <-results:
			if r.count < 0 {
				return
			}
			if r.final {
				accepted = r.count
			} else {
				completed++
			}
		case <-time.After(10 * time.Second):
			if closing {
				return
			}
		}
	}
	if active, total := s.snapshot(); active == 0 {
		println(total)
	}
}
