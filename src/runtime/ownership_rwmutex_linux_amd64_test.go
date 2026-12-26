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

func TestOwnershipReaderDrain(t *testing.T) {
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

// The ordinary test runtime must be able to stop the world while
// a checked lock is waiting in the kernel. Keep the conflicting lock
// held until GC finishes so the waiter cannot return early.
func TestOwnershipRWMutexWait(t *testing.T) {
	read, write := runtime.OwnershipRWMutexRLock, runtime.OwnershipRWMutexLock
	readUnlock, writeUnlock := runtime.OwnershipRWMutexRUnlock, runtime.OwnershipRWMutexUnlock
	for _, tc := range []struct {
		name            string
		hold, wait      func(*uint32, bool) bool
		release, finish func(*uint32)
	}{
		{"reader", write, read, writeUnlock, readUnlock},
		{"writer", read, write, readUnlock, writeUnlock},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var state uint32
			if !tc.hold(&state, true) {
				t.Fatal("failed to acquire uncontended lock")
			}
			acquired := make(chan bool, 1)
			go func() { acquired <- tc.wait(&state, false) }()
			timeout := time.After(20 * time.Second)
			for atomic.LoadUint32(&state)&runtime.OwnershipWaiters == 0 {
				select {
				case <-acquired:
					t.Fatal("waiter bypassed holder")
				case <-timeout:
					t.Fatal("waiter failed to register")
				default:
					runtime.Gosched()
				}
			}
			runtime.GC()
			tc.release(&state)
			select {
			case ok := <-acquired:
				if !ok {
					t.Fatal("waiter failed to acquire lock")
				}
			case <-timeout:
				t.Fatal("waiter failed to resume")
			}
			tc.finish(&state)
			if s := atomic.LoadUint32(&state); s != 0 {
				t.Fatalf("residual state %#x", s)
			}
		})
	}
}
