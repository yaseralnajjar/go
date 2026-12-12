// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

// OwnershipWaitFixture lives in static storage, as do the native queues it
// exercises. Zero denotes a nil link. An unknown pointer maps to -1.
type OwnershipWaitFixture struct {
	channel ownershipNativeChannel
	nodes   [4]ownershipWaitNode
}

func (f *OwnershipWaitFixture) id(s *sudog) int {
	if s == nil {
		return 0
	}
	for i := range f.nodes {
		if s == &f.nodes[i].link {
			return i + 1
		}
	}
	return -1
}

func (f *OwnershipWaitFixture) Put(send bool, id int) {
	ownershipWaitPut(&f.channel, send, &f.nodes[id-1])
}

func (f *OwnershipWaitFixture) Take(send bool) int {
	return f.id(ownershipWaitTake(&f.channel, send))
}

func (f *OwnershipWaitFixture) Remove(send bool, id int) {
	ownershipWaitRemove(&f.channel, send, &f.nodes[id-1])
}

func (f *OwnershipWaitFixture) Links(send bool) (first, last int, prev, next [4]int) {
	q := ownershipWaitQueue(&f.channel, send)
	for i := range f.nodes {
		prev[i], next[i] = f.id(f.nodes[i].link.prev), f.id(f.nodes[i].link.next)
	}
	return f.id(q.first), f.id(q.last), prev, next
}
