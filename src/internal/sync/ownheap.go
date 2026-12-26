// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.nogc && goownership.heap

package sync

// ownheap reports whether the memory of an object can be released as soon as
// the program is done with it (see package runtime).
//
// A goroutine that locks a Mutex may find out that it is the last one to use it,
// and release it, before the goroutine that has unlocked it returns from Unlock.
// So the last access of Unlock must be the step that lets others lock the Mutex,
// or a Semrelease that a goroutine in Lock still waits for.
//
// The first step of Unlock is to clear mutexLocked. If there are waiters, one of
// which has to be woken, that is not the last one. So mutexStarving is then set,
// too, and keeps all others from locking the Mutex until Unlock has decided whom
// to wake. If the Mutex really is in starvation mode, mutexHandoff is also set.
// To sum up, if ownheap is set,
//
//   - mutexStarving is set if there are waiters and mutexWoken is not set. If a
//     goroutine that spins sets mutexWoken, mutexStarving stays set until the
//     next Unlock.
//   - mutexHandoff is set only if mutexStarving is, and mutexWoken is not.
const ownheap = true

const (
	mutexHandoff = 1 << 3
	ownMutexBits = 1 // number of additional bits
)
