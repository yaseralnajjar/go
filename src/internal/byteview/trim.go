// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std || goownership

package byteview

import (
	"unicode"
	"unicode/utf8"
)

// TrimLeftIndex returns the start of the first rune outside cutset,
// or -1 if none remain. When space is set, trim Unicode white space.
func TrimLeftIndex(s, cutset string, space bool) int {
	for i, r := range s {
		if !trimMatch(r, cutset, space) {
			return i
		}
	}
	return -1
}

func trimMatch(r rune, cutset string, space bool) bool {
	if space {
		return unicode.IsSpace(r)
	}
	return ContainsRune(cutset, r)
}

// TrimRightIndex returns the end of the last rune outside cutset,
// or zero if none remain. When space is set, trim Unicode white space.
//
// Stop at the first nonmatch from the right. The last rune must start
// within the last UTFMax bytes. A range over just that suffix also
// handles malformed UTF-8, consuming one byte per decoding error.
func TrimRightIndex(s, cutset string, space bool) int {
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
