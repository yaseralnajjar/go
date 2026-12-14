// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

package byteview

import (
	"unicode"
	"unicode/utf8"
)

// EqualFold reports whether s and t, interpreted as UTF-8 strings,
// are equal under simple Unicode case-folding.
func EqualFold(s, t string) bool {
	// ASCII pairs always have the same width. Either byte can
	// start a non-ASCII match, as in "K" and the Kelvin sign.
	for i := range len(s) {
		if i >= len(t) {
			return false
		}
		a, b := s[i], t[i]
		if a|b >= utf8.RuneSelf {
			return equalFoldUnicode(s[i:], t[i:])
		}
		if a != b {
			lower := a | 0x20
			if lower < 'a' || lower > 'z' || lower != b|0x20 {
				return false
			}
		}
	}
	return len(s) == len(t)
}

func equalFoldUnicode(s, t string) bool {
	// Equivalent runes can occupy different numbers of bytes. Keep
	// both headers intact and advance t independently of the range.
	offset := 0
	for _, a := range s {
		i := offset
		if i < 0 || i >= len(t) {
			return false
		}
		b, n := utf8.DecodeRuneInString(t[i:])
		offset += n
		if a != b && !foldPair(a, b) {
			return false
		}
	}
	return offset == len(t)
}

func foldPair(a, b rune) bool {
	if a > b {
		a, b = b, a
	}
	if b < utf8.RuneSelf {
		return 'A' <= a && a <= 'Z' && b == a+'a'-'A'
	}
	// SimpleFold visits the other members in order until it wraps.
	r := unicode.SimpleFold(a)
	for a < r && r < b {
		r = unicode.SimpleFold(r)
	}
	return r == b
}
