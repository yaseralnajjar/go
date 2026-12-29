// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

// OwnershipTestBuffer is a detached scalar channel with no waiters.
type OwnershipTestBuffer struct{ ch ownershipChannel }

func (b *OwnershipTestBuffer) Init(n int) {
	ownershipBufferInit(&b.ch, uintptr(n), 0, nil)
}

// The buffer fuzzer runs one input at a time per process. Give it
// a static queue disjoint from the scheduler's own inline storage.
var ownershipTestInline ownershipInlineQueue

func (b *OwnershipTestBuffer) InitInline(n int) {
	ownershipBufferInit(&b.ch, uintptr(n), 0, &ownershipTestInline)
}

func (b *OwnershipTestBuffer) Push(word uint64) {
	ownershipBufferSlot(&b.ch, ownershipEnqueue).word = word
}

func (b *OwnershipTestBuffer) Pop() uint64 {
	return ownershipBufferSlot(&b.ch, ownershipDequeue).word
}

func (b *OwnershipTestBuffer) Replace(word uint64) uint64 {
	m := ownershipBufferSlot(&b.ch, ownershipRotate)
	old := m.word
	m.word = word
	return old
}

func (b *OwnershipTestBuffer) Len() int { return int(b.ch.count) }

func (b *OwnershipTestBuffer) TryCount() (int, bool) {
	return ownershipTryCount(&b.ch)
}

func (b *OwnershipTestBuffer) BusyCount() bool {
	b.ch.busy = 1
	_, ok := b.TryCount()
	held := b.ch.busy == 1
	b.ch.busy = 0
	return !ok && held
}

func (b *OwnershipTestBuffer) Free() bool {
	ownershipBufferRelease(&b.ch)
	return !b.ch.initialized && b.ch.inline == nil && b.ch.ring == nil && b.ch.count == 0
}

// Try shares the ring operation used by a concurrent worker. No
// scheduler state or native wait queue is needed in the detached test.
func (b *OwnershipTestBuffer) Try(word uint64, sending bool) (uint64, bool) {
	result, _, ok := ownershipTransfer(&b.ch, word, nil, sending)
	return result, ok
}
