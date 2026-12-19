// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "sync"

const items = 129

// Each item crosses two worker boundaries. Neither joining the sender
// nor closing the input may release an item still queued in the output.
func main() {
	var writers, relays sync.WaitGroup
	in := make(chan *int)
	out := make(chan *int, items)
	for range 4 {
		relays.Go(func() {
			for p := range in {
				*p += 1
				out <- p
			}
		})
	}
	for i := range items {
		writers.Go(func() {
			p := new(i - 1)
			in <- p
		})
	}
	writers.Wait()
	close(in)
	relays.Wait()
	close(out)

	var seen [items]bool
	n := 0
	for p := range out {
		i := *p
		if i < 0 || i >= items || seen[i] {
			return
		}
		seen[i] = true
		n++
	}
	if n == items {
		println("ok")
	}
}
