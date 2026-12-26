// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func reset(s []byte) { clear(s) }

//go:noinline
func fill(dst, src []byte) int { return copy(dst, src) }

func main() {
	const size = 8192
	const iterations = 1 << 15
	dst := make([]byte, size)
	src := make([]byte, size)
	for i := range src {
		src[i] = byte(i)
	}
	sum := 0
	for i := range iterations {
		j := i & (size - 1)
		sum += fill(dst, src)
		sum += int(dst[j])
		reset(dst)
		sum += int(dst[j])
	}
	if sum == iterations*size+(iterations/256)*(255*256/2) {
		println("ok")
	}
}
