// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const count = 1 << 20

type schedule struct {
	mask   uint64
	offset uint64
}

var config = &schedule{mask: 255, offset: 7}

func init() { config.offset++ }

func sum(out chan uint64, seed uint64) {
	var total uint64
	for i := range count {
		total += (uint64(i) + seed + config.offset) & config.mask
	}
	out <- total
}

func run(seed uint64) uint64 {
	out := make(chan uint64)
	go sum(out, seed)
	return <-out
}

func main() {
	seed := uint64(34)
	result := run(seed)
	// Each group of 256 iterations visits every masked value once.
	if result == count*255/2 && seed+config.offset == 42 {
		println("ok")
	}
}
