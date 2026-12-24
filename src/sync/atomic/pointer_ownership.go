// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

package atomic

// A Pointer is an atomic pointer of type *T.
// A Pointer must not be copied after first use.
type Pointer[T any] struct {
	_     [0]*T
	_     noCopy
	guard pointerLock
}

// Load atomically loads and returns the value stored in x.
func (x *Pointer[T]) Load() *T

// Store atomically stores val into x.
func (x *Pointer[T]) Store(val *T)

// Swap atomically stores new into x and returns the previous value.
func (x *Pointer[T]) Swap(new *T) *T

// CompareAndSwap atomically swaps the old and new values if the current value equals old.
func (x *Pointer[T]) CompareAndSwap(old, new *T) (swapped bool)

// The compiler splits each admitted Pointer into one private guard
// and one typed value. Every operation locks only around the copy.
type pointerLock struct {
	state uint32
	_     uint32
}

func (m *pointerLock) Lock()   { lock(&m.state) }
func (m *pointerLock) Unlock() { unlock(&m.state) }

//go:noescape
func lock(state *uint32)

//go:noescape
func unlock(state *uint32)

// A Value provides an atomic load and store of a consistently typed
// value. Its zero value returns nil from Load. A Value must not be
// copied after first use.
//
// The ownership compiler verifies the concrete type at each operation
// and places its storage beside a private guard.
type Value struct {
	_     noCopy
	guard pointerLock
}

// Load returns the most recently stored value, or nil before the first store.
func (v *Value) Load() (val any)

// Store sets the value to val.
func (v *Value) Store(val any)

// Swap stores new and returns the previous value.
func (v *Value) Swap(new any) (old any)

// CompareAndSwap replaces old with new if the current value equals old.
func (v *Value) CompareAndSwap(old, new any) (swapped bool)
