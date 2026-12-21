// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std || goownership

package byteview

// Replace builds an independent byte slice for both bytes and strings.
// It accepts arbitrary bytes, including invalid UTF-8, in all three inputs.
func Replace(s, old, new string, n int) []byte {
	if len(s) == 0 && (n == 0 || len(old) > 0) {
		return nil
	}
	b := make([]byte, 0, len(s))
	if n == 0 || old == new || len(old) > len(s) {
		b = append(b, s...)
		return b
	}
	start := 0
	if len(old) == 0 {
		// Range identifies boundaries, including one per malformed byte.
		// Copy the original bytes so malformed inputs are never re-encoded.
		for i := range s {
			if n == 0 {
				break
			}
			lo := start
			if 0 <= lo && lo <= i {
				b = append(b, s[lo:i]...)
			}
			b = append(b, new...)
			start = i
			if n > 0 {
				n--
			}
		}
	} else if len(old) == 1 {
		// A byte delimiter can match inside a UTF-8 sequence. Scan the
		// input once without constructing a suffix for each search.
		c := old[0]
		for i := range len(s) {
			if s[i] != c {
				continue
			}
			lo := start
			if 0 <= lo && lo <= i {
				b = append(b, s[lo:i]...)
			}
			b = append(b, new...)
			start = i + 1
			if n > 0 {
				n--
				if n == 0 {
					break
				}
			}
		}
	} else {
		// Each iteration consumes at least one byte, even if new is empty.
		for range len(s) {
			if n == 0 {
				break
			}
			lo := start
			if 0 <= lo && lo <= len(s) {
				j := Index(s[lo:], old)
				if j < 0 {
					break
				}
				hi := lo + j
				if lo <= hi && hi <= len(s) {
					b = append(b, s[lo:hi]...)
				}
				b = append(b, new...)
				start = hi + len(old)
				if n > 0 {
					n--
				}
			}
		}
	}
	lo := start
	if 0 <= lo && lo <= len(s) {
		b = append(b, s[lo:]...)
	}
	if len(old) == 0 && n != 0 {
		b = append(b, new...)
	}
	return b
}
