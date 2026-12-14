// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func fill(block []byte) int {
	var dst []byte
	for range 128 {
		dst = append(dst, block...)
	}
	dst = append(dst, dst...)
	sum := 0
	for _, x := range dst {
		sum += int(x)
	}
	return sum
}

func main() {
	var block [256]byte
	for i := range block {
		block[i] = byte(i)
	}
	sum := 0
	for range 256 {
		sum += fill(block[:])
	}
	if sum == 256*256*(255*256/2) {
		println("ok")
	}
}
