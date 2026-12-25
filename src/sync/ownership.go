// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

// Package sync provides mutual exclusion and task synchronization.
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

// Once performs exactly one action. It must not be copied after first use.
// The compiler lowers Do to a guarded initializer and proves that every
// path through the action reaches publication before unlocking.
type Once struct {
	done uint32
	m    Mutex
}

// Do runs f on the first call. Concurrent callers wait until f completes.
func (o *Once) Do(f func())

// OnceFunc returns a function that invokes f only once. Concurrent calls
// wait for the first call to complete. The compiler requires proof that
// the initializer cannot panic before lowering it to a guarded action.
func OnceFunc(f func()) func()

// A WaitGroup waits for a collection of tasks to finish.
// A WaitGroup must not be copied after first use.
//
// The ownership compiler verifies a complete set of launches and a
// matching Wait. It implements these operations with a private completion
// channel. No task retains a reference to the caller's WaitGroup.
type WaitGroup struct {
	state uint64
	sema  uint32
}

// Go calls f in a new goroutine and adds that task to wg.
// The function f must not panic.
func (wg *WaitGroup) Go(f func())

// Add adds delta to the task count. Checked launches require a positive
// constant count before the corresponding tasks start.
func (wg *WaitGroup) Add(delta int)

// Done decrements the task count when a task completes.
func (wg *WaitGroup) Done()

// Wait blocks until all tasks in wg have completed.
func (wg *WaitGroup) Wait()

// An RWMutex is a reader/writer mutual exclusion lock. Its zero value
// is unlocked. An RWMutex must not be copied after first use.
type RWMutex struct {
	state uint32
	_     [5]uint32
}

// Lock locks rw for writing.
func (rw *RWMutex) Lock() { rwlock(&rw.state, false) }

// TryLock tries to lock rw for writing and reports whether it succeeded.
func (rw *RWMutex) TryLock() bool { return rwlock(&rw.state, true) }

// Unlock unlocks rw for writing.
func (rw *RWMutex) Unlock() { rwunlock(&rw.state) }

// RLock locks rw for reading.
func (rw *RWMutex) RLock() { rlock(&rw.state, false) }

// TryRLock tries to lock rw for reading and reports whether it succeeded.
func (rw *RWMutex) TryRLock() bool { return rlock(&rw.state, true) }

// RUnlock undoes a single RLock call on rw.
func (rw *RWMutex) RUnlock() { runlock(&rw.state) }

//go:noescape
func rwlock(state *uint32, try bool) bool

//go:noescape
func rlock(state *uint32, try bool) bool

//go:noescape
func rwunlock(state *uint32)

//go:noescape
func runlock(state *uint32)
