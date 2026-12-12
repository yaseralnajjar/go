// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime_test

import (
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
