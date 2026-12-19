// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "sync"

const batch = 1024

//go:noinline
func producers() int { return 16 }

// The workers must keep running while both waits are pending. Neither
// channel can hold the stream. Each item has exactly two transfers.
func main() {
	n := producers()
	if n < 0 || n > 16 {
		return
	}
	in := make(chan *int)
	out := make(chan *int, 3)
	var readers, writers sync.WaitGroup
	for range 4 {
		readers.Go(func() {
			for p := range in {
				*p++
				out <- p
			}
		})
	}
	for i := range n {
		writers.Go(func() {
			for j := range batch {
				p := new(i*batch + j)
				in <- p
			}
		})
	}
	go func() { writers.Wait(); close(in) }()
	go func() { readers.Wait(); close(out) }()
	var seen [16 * batch]bool
	count := 0
	for p := range out {
		i := *p - 1
		if i < 0 || i >= len(seen) || seen[i] {
			return
		}
		seen[i] = true
		count++
	}
	if count == len(seen) {
		println("ok")
	}
}
