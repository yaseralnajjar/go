// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

var digest uint64

//go:noinline
func consume(i int) { digest = digest*31 + uint64(i) }

func save(n int) {
	for i := range min(n, 64) {
		defer consume(i)
	}
}

func main() {
	const rounds = 8192
	for i := range rounds {
		save(1 + i%64)
	}
	if digest == 5637183776728481792 {
		println("ok")
	}
}
