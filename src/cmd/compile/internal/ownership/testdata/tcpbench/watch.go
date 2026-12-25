// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcphandlers && tcpwatch

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"syscall"
	"time"

	"example.org/tcpbench/stream"
)

const connectionsPerWorker = 1

type reply struct {
	Sequence int   `json:"sequence"`
	Waiting  bool  `json:"waiting"`
	Changed  bool  `json:"changed"`
	Expired  bool  `json:"expired"`
	Canceled bool  `json:"canceled"`
	Invalid  bool  `json:"invalid"`
	Limit    int64 `json:"limit"`
}

type sequenceKey struct{}

type request struct {
	ctx  context.Context
	wait time.Duration
}

func (r *request) waitForChange(changed <-chan struct{}) reply {
	ctx, cancel := context.WithTimeout(r.ctx, r.wait)
	defer cancel()
	state := reply{Sequence: ctx.Value(sequenceKey{}).(int)}
	select {
	case <-changed:
		state.Changed = true
	case <-ctx.Done():
		state.Expired = ctx.Err() == context.DeadlineExceeded
		state.Canceled = ctx.Err() == context.Canceled
	}
	return state
}

// A new limit applies to subsequent polls. The acknowledgement and
// final reply report the same policy, including after cancellation.
type policy struct{ limit time.Duration }

// Switching topics affects future requests only. Each in-flight
// request keeps the handle observed before its acknowledgement.
type topics struct {
	mu      sync.RWMutex
	current chan struct{}
	policy  *policy
}

func (s *topics) watch(root context.Context, blue, green chan struct{}, fd int) int {
	total := 0
	r := bufio.NewReaderSize(descriptor(fd), 64)
	enc := json.NewEncoder(descriptor(fd))
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			break
		}
		sequence := total + 1
		response := reply{Sequence: sequence}
		raw := string(line)
		command := strings.TrimSuffix(raw, "\n")
		s.mu.RLock()
		changed := s.current
		rules := s.policy
		s.mu.RUnlock()
		if command == "blue" || command == "green" {
			useBlue := command == "blue"
			s.mu.Lock()
			if useBlue {
				s.current = blue
			} else {
				s.current = green
			}
			s.mu.Unlock()
			response.Changed = true
		} else if command == "publish" {
			select {
			case changed <- struct{}{}:
				response.Changed = true
			default:
				response.Invalid = true
			}
		} else {
			value := strings.TrimPrefix(command, "limit ")
			d, e := time.ParseDuration(value)
			if e != nil || d < 0 {
				response.Invalid = true
			} else if len(value) != len(command) {
				s.mu.Lock()
				s.policy = &policy{limit: d}
				s.mu.Unlock()
				response.Changed = true
			} else if d > rules.limit {
				response.Invalid = true
			} else {
				if err := enc.Encode(reply{Sequence: sequence, Waiting: true, Limit: int64(rules.limit)}); err != nil {
					break
				}
				ctx := context.WithValue(root, sequenceKey{}, sequence)
				poll := &request{ctx: ctx, wait: d}
				response = poll.waitForChange(changed)
				response.Limit = int64(rules.limit)
			}
		}
		if err := enc.Encode(response); err != nil {
			break
		}
		total++
		if response.Canceled {
			break
		}
	}

	return total
}

// A duration starts a long poll. A publisher on another connection
// can wake a waiter. EOF on the control stream stops the listener and
// cancels outstanding requests without waiting for their timeouts.
func main() {
	listener := listen()
	if listener < 0 {
		return
	}
	defer syscall.Close(listener)
	root, stop := context.WithCancel(context.Background())
	defer stop()
	blue := make(chan struct{}, 1)
	green := make(chan struct{}, 1)
	hub := &topics{current: blue}
	hub.mu.Lock()
	hub.policy = &policy{limit: 24 * time.Hour}
	hub.mu.Unlock()
	done := make(chan int)
	go func() {
		_, _ = io.Copy(io.Discard, stream.Stdin)
		stop()
		syscall.Shutdown(listener, syscall.SHUT_RDWR)
	}()
	const workers = 8
	for range workers {
		go func() {
			total := 0
			for {
				fd, _ := accept(listener)
				if fd < 0 {
					break
				}
				// Match net.TCPConn. An immediate result must not sit behind
				// the client's delayed acknowledgement of the waiting reply.
				if err := syscall.SetsockoptInt(fd, syscall.IPPROTO_TCP, syscall.TCP_NODELAY, 1); err != nil {
					syscall.Close(fd)
					continue
				}
				n := hub.watch(root, blue, green, fd)
				total += n
				syscall.Close(fd)
			}
			done <- total
		}()
	}
	total := 0
	for range workers {
		n := <-done
		total += n
	}
	println(total)
}
