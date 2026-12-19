// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

package strings

import (
	"internal/byteview"
	"unicode/utf8"
)

// IndexFunc returns the index into s of the first Unicode
// code point satisfying f(c), or -1 if none do.
func IndexFunc(s string, f func(rune) bool) int {
	for i, r := range s {
		if f(r) {
			return i
		}
	}
	return -1
}

// LastIndexFunc returns the index into s of the last
// Unicode code point satisfying f(c), or -1 if none do.
func LastIndexFunc(s string, f func(rune) bool) int {
	for end := len(s); end > 0; {
		i := end
		if i <= 0 || i > len(s) {
			break
		}
		// A trailing ASCII byte always starts a one-byte rune.
		end = i - 1
		r := rune(s[i-1])
		if r >= utf8.RuneSelf {
			last, size := byteview.LastRune(s[:i])
			r = last
			end = i - size
		}
		if f(r) {
			return end
		}
	}
	return -1
}
