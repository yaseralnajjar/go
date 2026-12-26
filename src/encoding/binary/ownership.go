// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

package binary

// AppendUvarint appends the varint-encoded form of x to buf.
func AppendUvarint(buf []byte, x uint64) []byte {
	tmp := make([]byte, MaxVarintLen64)
	// Encode into a private prefix. A uint64 has at most one bit
	// left after nine groups of seven.
	for i := range MaxVarintLen64 - 1 {
		if x < 0x80 {
			tmp[i] = byte(x)
			return append(buf, tmp[:i+1]...)
		}
		tmp[i] = byte(x) | 0x80
		x >>= 7
	}
	tmp[MaxVarintLen64-1] = byte(x)
	return append(buf, tmp...)
}

// PutUvarint encodes x into buf. The caller must provide enough space
// for any uint64, even when x happens to fit in fewer bytes.
func PutUvarint(buf []byte, x uint64) int {
	_ = buf[MaxVarintLen64-1]
	for i := range MaxVarintLen64 - 1 {
		if x < 0x80 {
			buf[i] = byte(x)
			return i + 1
		}
		buf[i] = byte(x) | 0x80
		x >>= 7
	}
	buf[MaxVarintLen64-1] = byte(x)
	return MaxVarintLen64
}

// PutVarint encodes x into buf. As with PutUvarint, buf must contain
// at least MaxVarintLen64 bytes.
func PutVarint(buf []byte, x int64) int {
	_ = buf[MaxVarintLen64-1]
	u := uint64(x) << 1
	if x < 0 {
		u = ^u
	}
	return PutUvarint(buf, u)
}
