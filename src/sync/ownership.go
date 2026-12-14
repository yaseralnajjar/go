// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

// Package sync provides mutual exclusion for checked critical sections.
package sync

import "sync/atomic"

// A Mutex is a mutual exclusion lock. Its zero value is unlocked.
// A Mutex must not be copied after first use.
type Mutex struct {
	state uint32
	_     uint32
}

// Lock locks m. If another thread holds the lock, Lock waits for it.
func (m *Mutex) Lock() { lock(&m.state) }

// TryLock tries to lock m and reports whether it succeeded.
func (m *Mutex) TryLock() bool { return atomic.CompareAndSwapUint32(&m.state, 0, 1) }

// Unlock unlocks m.
func (m *Mutex) Unlock() { unlock(&m.state) }

// The compiler supplies direct calls into the checked runtime.
//
//go:noescape
func lock(state *uint32)

//go:noescape
func unlock(state *uint32)
