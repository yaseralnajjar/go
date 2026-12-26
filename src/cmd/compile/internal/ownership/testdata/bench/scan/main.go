// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "encoding/binary"

func word(b []byte) uint64 { return binary.LittleEndian.Uint64(b) }

//go:noinline
func sum(b []byte) uint64 {
	var total uint64
	for len(b) >= 32 {
		total += word(b[0:8:len(b)])
		total += word(b[8:16:len(b)])
		total += word(b[16:24:len(b)])
		total += word(b[24:32:len(b)])
		b = b[32:len(b):len(b)]
	}
	for ; len(b) >= 8; b = b[8:] {
		total += word(b[:8])
	}
	for _, v := range b {
		total += uint64(v)
	}
	return total
}

func main() {
	const n, rounds = 4093, 32768
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*57 + 19)
	}
	var checksum uint64
	for range rounds {
		checksum += sum(b)
	}
	if checksum == 0xcf6a8621be330000 {
		println("ok")
	}
}
