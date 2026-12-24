// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcphandlers

package main

import (
	"context"
	"syscall"
	"time"

	"example.org/tcpbench/stats"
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
	listener int
	results  chan *report

	counts stats.Counters
}

func (s *service) handle(fd, port int) {
	s.counts.Start()
	n := echo(fd, port)
	if err := syscall.Close(fd); err != nil {
		n = -6
	}
	s.counts.Finish(n)
	r := new(report)
	r.count = n
	s.results <- r
}

func (s *service) acceptAll() {
	handle := s.handle
	accepted := 0
	for {
		fd, port := accept(s.listener)
		if fd < 0 {
			break
		}
		go handle(fd, port)
		accepted++
	}
	r := new(report)
	r.final = true
	r.count = accepted
	s.results <- r
}

func waitEOF() bool {
	var b [1]byte
	for {
		n, err := syscall.Read(0, b[:])
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return false
		}
		if n == 0 {
			return true
		}
	}
}

func shutdown(ctx context.Context, listener int, stopped chan<- bool) {
	<-ctx.Done()
	err := syscall.Shutdown(listener, syscall.SHUT_RDWR)
	stopped <- err == nil
}

func main() {
	listener := listen()
	if listener < 0 {
		return
	}
	defer syscall.Close(listener)
	s := &service{
		listener: listener,
		results:  make(chan *report, 8),
	}
	// EOF cancels acceptance. Existing handlers retain their connections
	// and publish a final report even after the listening socket shuts down.
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	stopped := make(chan bool)
	go s.acceptAll()
	go func() {
		if waitEOF() {
			stop()
			return
		}
		stopped <- false
	}()
	go shutdown(ctx, listener, stopped)

	accepted, completed := -1, 0
	closing := false
	for !closing || completed != accepted {
		select {
		case ok := <-stopped:
			if !ok {
				return
			}
			closing = true
		case r := <-s.results:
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
	if active, total := s.counts.Snapshot(); active == 0 {
		println(total)
	}
}
