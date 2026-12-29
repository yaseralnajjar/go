// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcpqueued

package main

import (
	"sync"
	"syscall"

	"example.org/tcpbench/frame"
)

const connectionsPerWorker = 8

// Vary the split of four workers between two launch sites. Check the
// shared counters against independently owned reports retained across
// every join, including rounds in which one site launches no workers.
func main() {
	fd := listen()
	if fd < 0 {
		return
	}
	defer syscall.Close(fd)

	// Derive one address before launch and the other inside the worker.
	// Both use the same shifted window into the backing array.
	storage := make([]int, 0, 7)
	stats := &frame.Stats{Processed: storage[2:6:7], Finished: new(int)}
	stats.Next = stats
	service := &frame.Service{Reads: stats, Writes: stats}
	var mu sync.Mutex
	var wg sync.WaitGroup
	const rounds = 32
	var observed int
	completed := make(chan *int, 4*rounds)
	for round := range rounds {
		left := round % 5
		right := 4 - left
		if left < 0 || left > 4 || right < 0 || right > 4 {
			return
		}
		for i := range left {
			base := (2 * i) & 3
			window := service.PreviousCounts()[base : base+1 : base+2]
			counter := &window[0]
			wg.Go(func() {
				n := serve(fd)
				mu.Lock()
				*counter += n
				*service.Writes.Next.Finished++
				mu.Unlock()
				completed <- new(n)
			})
		}
		wg.Add(right)
		for i := range right {
			go func() {
				defer wg.Done()
				counter := &service.Writes.Counts()[(2*i+1)&3]
				n := serve(fd)
				mu.Lock()
				*counter += n
				*service.Reads.Finished++
				mu.Unlock()
				completed <- new(n)
			}()
		}
		// Sample the live count under the workers' guard. After the
		// drain the parent has exclusive access through either alias.
		mu.Lock()
		progress := *service.Reads.Finished
		var sample int
		for i := range 4 {
			sample += service.Reads.Processed[i]
		}
		mu.Unlock()
		wg.Wait()
		if sample < observed {
			return
		}
		observed = sample
		if progress < 4*round || progress > *stats.Finished || *stats.Finished != 4*(round+1) {
			return
		}
	}

	close(completed)
	var reported, workers int
	for n := range completed {
		if *n < 0 {
			return
		}
		reported += *n
		workers++
	}
	old := service.Reads
	service.Reads = &frame.Stats{Processed: make([]int, 4), Finished: new(int), Next: old}
	var total int
	for i := range 4 {
		total += service.PreviousCounts()[i]
	}
	if observed <= total && total == reported && workers == 4*rounds {
		println(total)
	}
}
