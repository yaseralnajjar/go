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
// lets others lock the RWMutex, or a Semrelease that one of them still waits for.
// The other types of this package need no change for that. For Mutex and Cond,
// see internal/sync and package runtime.
const ownheap = true
