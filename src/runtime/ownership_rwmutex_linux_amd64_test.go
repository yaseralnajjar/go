// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime_test

import (
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// Blocking calls wait in the kernel without handing off a P. Leave a P
// for each of the two waiters and the thread driving the transitions.
func TestOwnershipReaderDrain(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(4))
	var state uint32
	read, write := runtime.OwnershipRWMutexRLock, runtime.OwnershipRWMutexLock
	done := time.After(20 * time.Second)
	for range 64 {
		if !read(&state, false) || !read(&state, true) || write(&state, true) {
			t.Fatal("expected two simultaneous readers")
		}
		wrote := make(chan bool, 1)
		go func() { wrote <- write(&state, false) }()
		// Wait for the reservation and wake obligation. The writer
		// can already be asleep or about to enter futex.
		for atomic.LoadUint32(&state) != runtime.OwnershipWriter|runtime.OwnershipWaiters|2 {
			select {
			case <-done:
				t.Fatal("writer did not reserve")
			default:
				runtime.Gosched()
			}
		}
		if read(&state, true) || write(&state, true) {
			t.Fatal("bypassed pending writer")
		}
		next := make(chan bool, 1)
		go func() { next <- read(&state, false) }()
		runtime.OwnershipRWMutexRUnlock(&state)
		select {
		case <-wrote:
			t.Fatal("writer entered before last reader left")
		case <-next:
			t.Fatal("new reader passed reserved writer")
		default:
		}
		runtime.OwnershipRWMutexRUnlock(&state)
		select {
		case ok := <-wrote:
			if !ok || read(&state, true) || write(&state, true) {
				t.Fatal("writer not exclusive")
			}
		case <-next:
			t.Fatal("reader entered before writer")
		case <-done:
			t.Fatal("lost writer wakeup")
		}
		runtime.OwnershipRWMutexUnlock(&state)
		select {
		case ok := <-next:
			if !ok {
				t.Fatal("reader failed")
			}
		case <-done:
			t.Fatal("lost reader wakeup")
		}
		runtime.OwnershipRWMutexRUnlock(&state)
		if !write(&state, true) {
			t.Fatal("idle write lock unavailable")
		}
		runtime.OwnershipRWMutexUnlock(&state)
		if s := atomic.LoadUint32(&state); s != 0 {
			t.Fatalf("residual state %#x", s)
		}
	}
}
