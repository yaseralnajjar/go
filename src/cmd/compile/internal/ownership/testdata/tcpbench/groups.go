// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcpgroups

package main

import (
	"sync"
	"syscall"

	"example.org/tcpbench/frame"
)

const connectionsPerWorker = 8

func main() {
	fd := listen()
	if fd < 0 {
		return
	}
	defer syscall.Close(fd)

	// Two launch sites share one listener. Keep separate totals and
	// check the completion counts before reusing any worker positions.
	var totals frame.Totals
	totals.Left = &frame.Counter{Workers: new(int), Bytes: new(int)}
	totals.Right = &frame.Counter{Workers: new(int), Bytes: new(int)}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for round := range 32 {
		for range 2 {
			wg.Go(func() {
				n := serve(fd)
				if n < 0 {
					return
				}
				mu.Lock()
				*totals.Left.Bytes += n
				*totals.Left.Workers++
				mu.Unlock()
			})
			wg.Go(func() {
				n := serve(fd)
				if n < 0 {
					return
				}
				mu.Lock()
				*totals.Right.Bytes += n
				*totals.Right.Workers++
				mu.Unlock()
			})
		}
		wg.Wait()
		if *totals.Left.Workers != 2*(round+1) || *totals.Right.Workers != 2*(round+1) {
			return
		}
	}
	println(*totals.Left.Bytes + *totals.Right.Bytes)
}
