// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package events collects counts and a checksum of valid JSON records.
package events

import (
	"encoding/json"
	"sync"

	"github.com/cespare/xxhash/v2"
)

// Totals is a consistent snapshot of a stream.
type Totals struct {
	Accepted, Rejected int
	Sum                uint64
}

// Stream can be shared between workers. The zero value is ready for use.
type Stream struct {
	mu     sync.RWMutex
	totals Totals
}

// Observe consumes a record without retaining its backing storage.
func (s *Stream) Observe(record []byte) {
	valid := json.Valid(record)
	var digest uint64
	if valid {
		digest = xxhash.Sum64(record)
	}
	s.mu.Lock()
	if valid {
		s.totals.Accepted++
		s.totals.Sum += digest
	} else {
		s.totals.Rejected++
	}
	s.mu.Unlock()
}

// Snapshot returns all counters from a single read under the lock.
func (s *Stream) Snapshot() Totals {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.totals
}
