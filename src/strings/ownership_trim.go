// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

package strings

import (
	"unicode"
	"unicode/utf8"
)

// TrimLeft returns s without leading code points in cutset.
func TrimLeft(s, cutset string) string {
	for i, r := range s {
		if !ContainsRune(cutset, r) {
			return s[i:]
		}
	}
	return s[:0]
}

// TrimRight returns s without trailing code points in cutset.
func TrimRight(s, cutset string) string {
	hi := trimRightIndex(s, cutset, false)
	if hi >= 0 && hi <= len(s) {
		return s[:hi]
	}
	return s
}

// Trim returns s without leading and trailing code points in cutset.
func Trim(s, cutset string) string {
	return trimRunes(s, cutset, false)
}

// TrimSpace returns s without leading and trailing Unicode white space.
func TrimSpace(s string) string {
	return trimRunes(s, "", true)
}

func trimMatch(r rune, cutset string, space bool) bool {
	if space {
		return unicode.IsSpace(r)
	}
	return ContainsRune(cutset, r)
}

func trimRunes(s, cutset string, space bool) string {
	for lo, r := range s {
		if !trimMatch(r, cutset, space) {
			hi := trimRightIndex(s, cutset, space)
			if lo <= hi && hi <= len(s) {
				return s[lo:hi]
			}
		}
	}
	return s[:0]
}

// Stop at the first nonmatch from the right. The last rune must start
// within the last UTFMax bytes. A range over just that suffix also
// handles malformed UTF-8, consuming one byte per decoding error.
func trimRightIndex(s, cutset string, space bool) int {
	end := len(s)
	for {
		last := end - 1
		if last < 0 || last >= len(s) {
			return 0
		}
		hi := last + 1
		start := last
		r := rune(s[last])
		if r >= utf8.RuneSelf {
			lo := max(0, hi-utf8.UTFMax)
			if 0 <= lo && lo <= hi && hi <= len(s) {
				for i, v := range s[lo:hi] {
					start = lo + i
					r = v
				}
			}
		}
		if !trimMatch(r, cutset, space) {
			return hi
		}
		end = start
	}
}
