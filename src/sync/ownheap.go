// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.nogc && goownership.heap

package sync

// ownheap reports whether the memory of an object can be released as soon as
// the program is done with it (see package runtime).
//
// A goroutine that has locked an RWMutex, for reading or writing, may find out
// that it is the last one to use it, and release it, before the goroutine that
// has unlocked it returns. So the last access of Unlock must be the step that
// lets others lock the RWMutex, or happen while a goroutine is in Lock that
// cannot return before.
//
// For Mutex and Cond, see internal/sync and package runtime. Pool and WaitGroup
// need no change. Once and Map have none, but they do not tell when others are
// done: the call of Do or Store whose effect a goroutine sees may still have to
// unlock a mutex.
const ownheap = true

// ownRWMutexBits is 1 because two writers can have changed readerCount at the
// same time, one in Lock and one in Unlock.
const ownRWMutexBits = 1
