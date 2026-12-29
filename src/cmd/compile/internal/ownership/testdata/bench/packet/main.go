// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "example.org/packet/leaf"

//go:noinline
func checksum(i int) int {
	p := leaf.New()
	p.Sequence = i
	p.Data[0] = byte(i)
	p.Data[1] = byte(i >> 8)
	p.Data[63] = p.Data[0] ^ p.Data[1]
	return int(p.Data[63]) + int(p.Data[32]) + (p.Sequence & 7)
}

func main() {
	const count = 1 << 22
	sum := 0
	for i := range count {
		sum += checksum(i)
	}
	// Over a complete cycle, the XOR visits each byte equally often.
	if sum == (255+7)*(count/2) {
		println("ok")
	}
}
