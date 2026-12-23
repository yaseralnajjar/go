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

	stats := &frame.Stats{Processed: new([4]int), Finished: new(int)}
	stats.Next = stats
	service := frame.Service{Reads: stats, Writes: stats}
	var mu sync.Mutex
	var wg sync.WaitGroup
	const rounds = 32
	completed := make(chan *int, 4*rounds)
	for round := range rounds {
		left := round % 5
		right := 4 - left
		if left < 0 || left > 4 || right < 0 || right > 4 {
			return
		}
		for i := range left {
			wg.Go(func() {
				n := serve(fd)
				mu.Lock()
				service.Reads.Next.Processed[(2*i)&3] += n
				*service.Writes.Next.Finished++
				mu.Unlock()
				completed <- new(n)
			})
		}
		wg.Add(right)
		for i := range right {
			go func() {
				defer wg.Done()
				n := serve(fd)
				mu.Lock()
				service.Writes.Processed[(2*i+1)&3] += n
				*service.Reads.Finished++
				mu.Unlock()
				completed <- new(n)
			}()
		}
		wg.Wait()
		if *stats.Finished != 4*(round+1) {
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
	service.Reads = &frame.Stats{Processed: new([4]int), Finished: new(int), Next: old}
	var total int
	for i := range 4 {
		total += service.Reads.Next.Processed[i]
	}
	if total == reported && workers == 4*rounds {
		println(total)
	}
}
