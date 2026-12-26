// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"sync"

	"github.com/cespare/xxhash/v2"
)

//go:noinline
func workers() int { return 16 }

func digest(i int) uint64 {
	var b [8]byte
	for j := range b {
		b[j] = byte(i >> (8 * j))
	}
	return xxhash.Sum64(b[:])
}

const batch = 1024

func produce(in chan<- *uint64, i int) {
	for j := range batch {
		in <- new(digest(i*batch + j))
	}
}

// Two independent producer groups feed the same unbuffered channel.
// Closing it lets the relays finish and the final results drain.
func main() {
	n := workers()
	if n < 0 || n > 16 {
		return
	}
	in := make(chan *uint64)
	out := make(chan *uint64, 3)
	var first, rest, relays sync.WaitGroup
	for range 4 {
		relays.Go(func() {
			for p := range in {
				*p++
				out <- p
			}
		})
	}
	for i := range 3 {
		first.Go(func() { produce(in, i) })
	}
	for i := range n {
		rest.Go(func() { produce(in, i+3) })
	}
	go func() {
		first.Wait()
		rest.Wait()
		close(in)
	}()
	go func() {
		relays.Wait()
		close(out)
	}()

	var sum, xor uint64
	count := 0
	for p := range out {
		sum += *p
		xor ^= *p
		count++
	}
	// Check against a serial computation with an independent encoder.
	for i := range (n + 3) * batch {
		var b [8]byte
		v := i
		for j := range b {
			b[j] = byte(v)
			v >>= 8
		}
		h := xxhash.Sum64(b[:]) + 1
		sum -= h
		xor ^= h
	}
	if count == (n+3)*batch && sum == 0 && xor == 0 {
		println("ok")
	}
}
