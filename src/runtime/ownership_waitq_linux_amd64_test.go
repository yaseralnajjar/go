// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime_test

import (
	"internal/abi/ownershipabi"
	"math/rand/v2"
	"runtime"
	"slices"
	"testing"
)

var waitFixture runtime.OwnershipWaitFixture

func TestOwnershipWaitQueues(t *testing.T) {
	// At most one queue can own a node. Keep independent FIFO lists as the
	// oracle and compare every link, including nodes that have been removed.
	var queues [2][]int
	check := func(step int) {
		t.Helper()
		var prev, next [4]int
		for _, q := range queues {
			for i := 1; i < len(q); i++ {
				prev[q[i]-1], next[q[i-1]-1] = q[i-1], q[i]
			}
		}
		for i, q := range queues {
			var first, last int
			if len(q) > 0 {
				first, last = q[0], q[len(q)-1]
			}
			head, tail, p, n := waitFixture.Links(i == 1)
			if head != first || tail != last || p != prev || n != next {
				t.Fatalf("step %d: queues %v: head=%d tail=%d prev=%v next=%v", step, queues, head, tail, p, n)
			}
		}
	}
	r := rand.New(rand.NewPCG(23, 71))
	var removed [5]bool // absent, sole node, head, middle, tail
	for step := range 10000 {
		dir, id := r.IntN(2), 1+r.IntN(4)
		send := dir == 1
		q := queues[dir]
		switch r.IntN(3) {
		case 0:
			if !slices.Contains(q, id) && !slices.Contains(queues[1-dir], id) {
				waitFixture.Put(send, id)
				queues[dir] = append(q, id)
			}
		case 1:
			got := waitFixture.Take(send)
			if len(q) == 0 {
				if got != 0 {
					t.Fatalf("step %d: empty queue returned %d", step, got)
				}
			} else {
				if got != q[0] {
					t.Fatalf("step %d: take from %v returned %d", step, q, got)
				}
				queues[dir] = q[1:]
			}
		case 2:
			if slices.Contains(queues[1-dir], id) {
				break
			}
			waitFixture.Remove(send, id)
			i := slices.Index(q, id)
			switch {
			case i < 0:
				removed[0] = true
			case len(q) == 1:
				removed[1] = true
			case i == 0:
				removed[2] = true
			case i == len(q)-1:
				removed[4] = true
			default:
				removed[3] = true
			}
			if i >= 0 {
				queues[dir] = slices.Delete(q, i, i+1)
			}
		}
		check(step)
	}
	for i, q := range queues {
		for _, want := range q {
			if got := waitFixture.Take(i == 1); got != want {
				t.Fatalf("final drain: got %d, want %d", got, want)
			}
		}
		queues[i] = nil
	}
	check(10000)
	if slices.Contains(removed[:], false) {
		t.Fatalf("incomplete remove coverage: %v", removed)
	}
}

func TestOwnershipChoose(t *testing.T) {
	// Exhaust the small readiness sets and check sparse and dense masks
	// spanning the entire word. Include repeated channels as separate bits.
	check := func(mask uint64) {
		t.Helper()
		var seen uint64
		for seed := uint64(1); seed <= 4096; seed++ {
			i := runtime.OwnershipChoose(mask, seed)
			if mask == 0 && i == -1 {
				continue
			}
			if i < 0 || i >= 64 || mask&(1<<i) == 0 {
				t.Fatalf("mask %#x seed %d: chose %d", mask, seed, i)
			}
			seen |= 1 << i
		}
		if seen != mask {
			t.Fatalf("mask %#x: never chose %#x", mask, mask&^seen)
		}
	}
	for i := range 256 {
		check(uint64(i))
	}
	check(1 << 63)
	check(1<<63 | 1<<32 | 1)
	check(^uint64(0))
}

func FuzzOwnershipSelectors(f *testing.F) {
	// Toggle main and the workers at both ends of the queue. A probe must
	// leave all arms registered. A claim or cancellation removes every arm.
	f.Add([]byte{64, 3, 0, 4, 63, 0, 128, 3, 129, 3, 131, 1, 0, 1})
	var full []byte
	for i := range 65 {
		full = append(full, byte(i), byte(i%16))
	}
	for i := range 65 {
		full = append(full, 129, byte(i%4))
	}
	f.Add(full)
	f.Fuzz(func(t *testing.T, ops []byte) {
		runtime.OwnershipTestSelectReset()
		defer runtime.OwnershipTestSelectReset()
		// Odd channels transfer pointers, even channels transfer words.
		runtime.OwnershipTestSelectPointers()
		var order []uint8
		// Exercise channels that differ only above the low byte.
		ids := [...]uint32{0, 1, 256, 257, 512, 513, 1022, 1023}
		var send, recv [66]uint32
		ops = ops[:min(len(ops), 4096)]
		for i := 0; i+1 < len(ops); i += 2 {
			op, arg := ops[i], ops[i+1]
			if op < 128 {
				id := op%65 + 1
				if !runtime.OwnershipTestSelectToggle(id, ids[arg&7], ids[arg>>3&7]) {
					t.Fatalf("step %d: cancellation retained a pointer", i/2)
				}
				if j := slices.Index(order, id); j >= 0 {
					order = slices.Delete(order, j, j+1)
				} else {
					order = append(order, id)
					send[id], recv[id] = ids[arg&7], ids[arg>>3&7]
				}
			} else {
				channel, sending, claim := ids[arg&7], op&2 != 0, op&1 != 0
				var want uint8
				for j, id := range order {
					if sending && recv[id] == channel || !sending && send[id] == channel {
						want = id
						if claim {
							order = slices.Delete(order, j, j+1)
						}
						break
					}
				}
				if got := runtime.OwnershipTestSelectPeer(channel, sending, claim); got != want {
					t.Fatalf("step %d: selected %d, want %d", i/2, got, want)
				}
			}
			// Each toggle offers a pair in each direction, possibly
			// all on the same channel. Recount from the independent FIFO.
			for _, c := range ids {
				var want uint64
				for _, id := range order {
					if send[id] == c {
						want += 2
					}
					if recv[id] == c {
						want += 2
					}
				}
				if got := runtime.OwnershipTestSelectArms(c); got != want {
					t.Fatalf("step %d: channel %d has %d cases, want %d", i/2, c, got, want)
				}
			}
			if !runtime.OwnershipTestSelectOrder(order) {
				t.Fatalf("step %d: wrong queue links, want %v", i/2, order)
			}
		}
	})
}

func TestOwnershipChannelTable(t *testing.T) {
	runtime.OwnershipTestSelectReset()
	defer runtime.OwnershipTestSelectReset()
	for _, n := range []uintptr{1, 4, 5, 17, 511, 512, 513, 1<<16 + 2, 4} {
		cells, pages := runtime.OwnershipPoolBits()
		if !runtime.OwnershipTestChannelTable(n) || !runtime.OwnershipTestChannelsRetired() {
			t.Fatalf("%d channels: invalid handle or storage", n)
		}
		if c, p := runtime.OwnershipPoolBits(); c != cells || p != pages {
			t.Fatalf("%d channels: pooled allocation leak", n)
		}
	}
}

func TestOwnershipSelectionLayout(t *testing.T) {
	if !runtime.OwnershipTestSelectionLayout() {
		t.Fatal("worker and selection records do not match the typed block layout")
	}
}

func TestOwnershipWorkerGrowth(t *testing.T) {
	for i := range 3 {
		if !runtime.OwnershipTestWorkerGrowth() {
			t.Fatalf("unstable worker or wait node in round %d", i)
		}
	}
}

func TestOwnershipWorkerLayout(t *testing.T) {
	for features := uintptr(0); features <= ownershipabi.WorkerAll; features++ {
		for width := uint64(ownershipabi.InlineWorkers); width <= 2048; width *= 2 {
			if !runtime.OwnershipTestWorkerLayout(features, width) {
				t.Fatalf("features %03b width %d", features, width)
			}
		}
	}
}
