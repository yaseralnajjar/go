// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "encoding/binary"

//go:noinline
func word(b []byte) uint32 {
	if len(b) < 4 {
		return 0
	}
	return binary.BigEndian.Uint32(b)
}

//go:noinline
func read(b []byte, i int) (v uint32) {
	defer func() {
		if recover() != nil {
			v = 0
		}
	}()
	block := b[i : i+4 : i+4]
	return word(block)
}

func main() {
	const n = 1 << 22
	b := make([]byte, 1024)
	for i := range b {
		b[i] = 1
	}
	var sum uint64
	for i := range n {
		sum += uint64(read(b, i&1023))
	}
	if sum == (n/1024)*1021*0x01010101 {
		println("ok")
	}
}
