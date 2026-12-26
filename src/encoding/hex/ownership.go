// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

// Package hex implements hexadecimal encoding.
package hex

const hextable = "0123456789abcdef"

// EncodedLen returns the encoded length of n source bytes.
func EncodedLen(n int) int { return n * 2 }

// DecodedLen returns the decoded length of n hexadecimal digits.
func DecodedLen(n int) int { return n / 2 }

// EncodeToString returns the hexadecimal encoding of src.
func EncodeToString(src []byte) string {
	// Bound the capacity hint by the target's maximum allocation.
	// A complete buffer can transfer directly to the returned string.
	n := 2 * min(len(src), 1<<47)
	dst := make([]byte, 0, n)
	for _, v := range src {
		dst = append(dst, hextable[v>>4], hextable[v&15])
	}
	return string(dst)
}

// Encode writes the hexadecimal encoding to dst and returns its length.
func Encode(dst, src []byte) int {
	for i, v := range src {
		dst[2*i] = hextable[v>>4]
		dst[2*i+1] = hextable[v&15]
	}
	return len(src) * 2
}
