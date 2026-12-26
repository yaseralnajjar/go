// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "github.com/cespare/xxhash/v2"

const shards = 128

type node[T any] struct {
	value T
	next  *node[T]
}

func prepend[T any](head *node[T], value T) *node[T] {
	return &node[T]{value: value, next: head}
}

func hash(id, salt int, out chan<- *uint64) {
	var input [8]byte
	for i := range input {
		input[i] = byte(id + i*salt)
	}
	digest := xxhash.Sum64(input[:])
	out <- new(digest)
}

func split(lo, salt int, out chan<- *uint64) {
	go hash(lo, salt, out)
	lo++
	salt += 2
	go hash(lo, salt, out)
}

// Compute pairs in parallel, transfer each digest once, then consume
// the list in reverse arrival order. The sequential check uses the same
// inputs in shard order and is independent of the schedule.
func main() {
	out := make(chan *uint64, 7)
	for i := range shards / 2 {
		go split(2*i, 4*i+1, out)
	}
	var head *node[uint64]
	for range shards {
		p := <-out
		head = prepend(head, *p)
	}
	var sum, xor uint64
	for head != nil {
		p := head
		sum += p.value
		xor ^= p.value
		head = head.next
	}
	for i := range shards {
		var input [8]byte
		for j := range input {
			input[j] = byte(i + j*(2*i+1))
		}
		digest := xxhash.Sum64(input[:])
		sum -= digest
		xor ^= digest
	}
	if sum == 0 && xor == 0 {
		println("ok")
	}
}
