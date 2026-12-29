// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const (
	workers = 64
	samples = 1 << 16
	bins    = 256
)

type histogram struct {
	id    int
	count [bins]int
}

// Each odd stride visits every bin once per block of 256 samples.
// Check the entire distribution, including cold storage on reuse.
func tally(h *histogram, job *int, out chan<- *histogram) {
	id := *job
	h.id = id
	stride := 2*id + 1
	for i := range samples {
		h.count[(i*stride+id)&(bins-1)]++
	}
	out <- h
}

func main() {
	out := make(chan *histogram, 4)
	for i := range workers {
		go tally(new(histogram), new(i), out)
	}
	var seen [workers]bool
	for range workers {
		h := <-out
		id := h.id
		if id < 0 || id >= workers || seen[id] {
			return
		}
		seen[id] = true
		for i := range bins {
			if h.count[i] != samples/bins {
				return
			}
		}
	}
	println("ok")
}
