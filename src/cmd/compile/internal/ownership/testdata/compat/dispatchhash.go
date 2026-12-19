// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "github.com/cespare/xxhash/v2"

var prefix = [...]byte{'a', 'b', 'c'}

func short(n int, out chan<- *uint64) {
	digest := xxhash.Sum64(prefix[:1:1])
	p := new(digest ^ uint64(n))
	out <- p
}

func full(n int, out chan<- *uint64) {
	digest := xxhash.Sum64(prefix[:])
	p := new(digest ^ uint64(n))
	out <- p
}

func dispatch(n int, out chan<- *uint64) {
	if n&1 == 0 {
		go short(n, out)
	} else {
		go full(n, out)
	}
}

func index(digest uint64) uint64 {
	if i := digest ^ 0xd24ec4f1a98c6e5b; i < 128 && i&1 == 0 {
		return i
	}
	if i := digest ^ 0x44bc2cf5ad770999; i < 128 && i&1 != 0 {
		return i
	}
	return 128
}

// Check each payload independent of scheduling and worker reuse.
func main() {
	out := make(chan *uint64, 5)
	for i := range 128 {
		go dispatch(i, out)
	}
	var seen [128]bool
	for range 128 {
		p := <-out
		i := index(*p)
		if i >= 128 || seen[i] {
			return
		}
		seen[i] = true
	}
	println("ok")
}
