// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

package strings

import "internal/byteview"

// TrimLeft returns s without leading code points in cutset.
func TrimLeft(s, cutset string) string {
	lo := byteview.TrimLeftIndex(s, cutset, false)
	if lo >= 0 && lo <= len(s) {
		return s[lo:]
	}
	return s[:0]
}

// TrimRight returns s without trailing code points in cutset.
func TrimRight(s, cutset string) string {
	hi := byteview.TrimRightIndex(s, cutset, false)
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

func trimRunes(s, cutset string, space bool) string {
	lo := byteview.TrimLeftIndex(s, cutset, space)
	if lo >= 0 {
		hi := byteview.TrimRightIndex(s, cutset, space)
		if lo <= hi && hi <= len(s) {
			return s[lo:hi]
		}
	}
	return s[:0]
}
