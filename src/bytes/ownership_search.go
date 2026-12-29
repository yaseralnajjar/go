// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

package bytes

import (
	"internal/byteview"
	"unicode/utf8"
)

// IndexFunc interprets s as a sequence of UTF-8-encoded code points.
// It returns the byte index in s of the first Unicode
// code point satisfying f(c), or -1 if none do.
func IndexFunc(s []byte, f func(r rune) bool) int {
	for start := 0; ; {
		i := start
		if i < 0 || i >= len(s) {
			break
		}
		r, size := utf8.DecodeRune(s[i:])
		if f(r) {
			return i
		}
		start = i + size
	}
	return -1
}

// LastIndexFunc interprets s as a sequence of UTF-8-encoded code points.
// It returns the byte index in s of the last Unicode
// code point satisfying f(c), or -1 if none do.
func LastIndexFunc(s []byte, f func(r rune) bool) int {
	for end := len(s); end > 0; {
		i := end
		if i <= 0 || i > len(s) {
			break
		}
		// A trailing ASCII byte always starts a one-byte rune.
		end = i - 1
		r := rune(s[i-1])
		if r >= utf8.RuneSelf {
			last, size := byteview.LastRune(string(s[:i]))
			r = last
			end = i - size
		}
		if f(r) {
			return end
		}
	}
	return -1
}
