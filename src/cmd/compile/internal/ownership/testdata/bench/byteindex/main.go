// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "bytes"

//go:noinline
func locate(text, pattern []byte) int { return bytes.Index(text, pattern) }

func main() {
	const size = 4096
	const rounds = 8192
	word := []byte{'o', 'w', 'n', 'e', 'r', 's', 'h', 'i', 'p'}
	b := make([]byte, size)
	for i := range b {
		b[i] = 'o'
	}
	copy(b[size-9:], word)
	sum := 0
	for range rounds {
		sum += locate(b, word)
	}
	if sum == rounds*(size-9) {
		println("ok")
	}
}
