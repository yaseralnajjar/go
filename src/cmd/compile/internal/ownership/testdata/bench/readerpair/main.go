// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"encoding/binary"
	"io"
)

// Both sources produce short reads. One advances through a byte
// sequence, the other repeats a single byte.
type sequence struct{ next byte }

func (s *sequence) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	p[0] = s.next
	s.next++
	return 1, nil
}

type repeated byte

func (v repeated) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	p[0] = byte(v)
	return 1, nil
}

func word(r io.Reader, p []byte) uint32 {
	n, err := io.ReadFull(r, p)
	if err != nil || n != 4 {
		return 0
	}
	return binary.BigEndian.Uint32(p)
}

func pair(a, b io.Reader, p []byte) uint64 {
	hi := word(a, p)
	lo := word(b, p)
	return uint64(hi)<<32 | uint64(lo)
}

const records = 1 << 15

func main() {
	p := make([]byte, 4)
	s := new(sequence)
	var checksum uint64
	for i := range records {
		v := repeated(i)
		checksum = checksum*31 + pair(s, v, p)
		checksum = checksum*31 + pair(v, s, p)
	}
	if checksum == 0x234890eed09c000 && s.next == 0 {
		println("ok")
	}
}
