// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "strings"

//go:noinline
func locate(text, pattern string) int {
	return strings.Index(text, pattern)
}

func main() {
	const size = 4096
	const n = 8192
	const word = "ownership"
	b := make([]byte, size)
	for i := range b {
		b[i] = 'o'
	}
	copy(b[size-len(word):], word)
	s := string(b)
	sum := 0
	for range n {
		sum += locate(s, word)
	}
	if sum == n*(size-len(word)) {
		println("ok")
	}
}
