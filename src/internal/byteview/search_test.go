// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package byteview

import (
	"strings"
	"testing"
)

// Exercise every alignment, the transition to the scalar tail, and
// runs of 0x01 after a zero in the XOR word.
func TestBytePositions(t *testing.T) {
	for value := range 256 {
		c := byte(value)
		var buf [80]byte
		for i := range buf {
			buf[i] = c ^ 1
		}
		for i := range buf {
			buf[i] = c
			s := string(buf[:])
			for off := range 8 {
				for _, end := range []int{off, off + 7, off + 8, off + 9, off + 31, off + 32, len(s)} {
					part := s[off:end]
					if got, want := IndexByte(part, c), strings.IndexByte(part, c); got != want {
						t.Fatalf("byte %#x at %d in [%d:%d]: got %d, want %d", c, i, off, end, got, want)
					}
				}
			}
			buf[i] = c ^ 1
		}
	}
}

// Select every subset of byte positions in a word. Exercise adjacent
// matches and non-matches that differ in either the low or high bit.
func TestCountByte(t *testing.T) {
	for value := range 256 {
		c := byte(value)
		for mask := range 256 {
			var buf [16]byte
			for i := range 8 {
				buf[i], buf[i+8] = c, c
				if mask&(1<<i) == 0 {
					buf[i] ^= 1
					buf[i+8] ^= 0x80
				}
			}
			s := string(buf[:])
			for start := range 8 {
				part := s[start:]
				if got, want := CountByte(part, c), strings.Count(part, string([]byte{c})); got != want {
					t.Fatalf("CountByte(%x, %#x) = %d, want %d", part, c, got, want)
				}
			}
		}
	}
}

func FuzzSearch(f *testing.F) {
	f.Add("", "", byte(0))
	f.Add(strings.Repeat("a", 63)+"ab", "ab", byte('b'))
	f.Add(strings.Repeat("a", 85), "ba", byte('a'))
	f.Add(strings.Repeat("\xff\x00", 32)+"b", "\x00b", byte(0xff))
	f.Fuzz(func(t *testing.T, s, sub string, c byte) {
		if len(s) > 65536 || len(sub) > 256 {
			return
		}
		if got, want := Count(s, sub), strings.Count(s, sub); got != want {
			t.Fatalf("Count = %d, want %d", got, want)
		}
		if got, want := CountByte(s, c), strings.Count(s, string([]byte{c})); got != want {
			t.Fatalf("countByte = %d, want %d", got, want)
		}
		if got, want := IndexByte(s, c), strings.IndexByte(s, c); got != want {
			t.Fatalf("IndexByte = %d, want %d", got, want)
		}
		if got, want := Index(s, sub), strings.Index(s, sub); got != want {
			t.Fatalf("Index = %d, want %d", got, want)
		}
	})
}
