// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"strings"

	"github.com/cespare/xxhash/v2"
)

// Normalize a key inside the worker. The send may park while both
// snapshots and the separately sized byte buffer are still owned.
func digest(out chan<- uint64) {
	for i := range 4096 {
		s := strings.ToValidUTF8(" \xff\xfeABπC\t", " ")
		text := strings.TrimFunc(s, func(r rune) bool { return r <= ' ' })
		short := i&1 != 0
		key := strings.Map(func(r rune) rune {
			if r == 'π' || short && r > 'A' {
				return -1
			}
			return r + 'a' - 'A'
		}, text)
		b := make([]byte, len(key))
		copy(b, key)
		out <- xxhash.Sum64(b)
	}
}

func main() {
	out := make(chan uint64)
	go digest(out)
	for i := range 4096 {
		// Alternate the reference digests for "abc" and "a".
		sum := <-out
		if i&1 == 0 && sum != 0x44bc2cf5ad770999 || i&1 != 0 && sum != 0xd24ec4f1a98c6e5b {
			return
		}
	}
	println("ok")
}
