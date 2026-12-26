// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "encoding/binary"

type header struct {
	tag, size uint32
}

//go:noinline
func decode(b []byte) *header {
	return &header{
		tag:  binary.BigEndian.Uint32(b),
		size: binary.BigEndian.Uint32(b[4:]),
	}
}

func main() {
	const count = 1 << 17
	b := make([]byte, 8)
	for i := range count {
		binary.BigEndian.PutUint32(b, uint32(i))
		binary.BigEndian.PutUint32(b[4:], uint32(count-i))
		h := decode(b)
		if h.tag != uint32(i) || h.size != uint32(count-i) {
			return
		}
	}
	println("ok")
}
